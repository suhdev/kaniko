/*
Copyright 2026 Google LLC

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package progress

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/suhdev/kaniko/pkg/tracing"
)

// fakeClock moves one second every time it is read.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time {
	c.t = c.t.Add(time.Second)
	return c.t
}

func newTestRecorder(t *testing.T, format logrus.Formatter) (*Recorder, *bytes.Buffer, *tracetest.SpanRecorder) {
	t.Helper()
	spans := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	t.Cleanup(tracing.SetTracerForTesting(provider.Tracer("test")))

	logger := logrus.StandardLogger()
	var out bytes.Buffer
	oldOut, oldFormatter, oldLevel := logger.Out, logger.Formatter, logger.Level
	logger.SetOutput(&out)
	logger.SetFormatter(format)
	logger.SetLevel(logrus.InfoLevel)
	t.Cleanup(func() {
		logger.SetOutput(oldOut)
		logger.SetFormatter(oldFormatter)
		logger.SetLevel(oldLevel)
	})

	clock := &fakeClock{t: time.Unix(0, 0)}
	r := New(context.Background())
	r.now = clock.now
	r.start = clock.now()
	return r, &out, spans
}

// build records a two-stage build whose first stage has two steps, the
// first from the cache, and whose second stage is taken from the cache.
func build(r *Recorder, runErr error) {
	r.BeginPlatform("linux/amd64")
	r.BeginStage(0, 2, "builder")
	r.Phase("cache lookup")(nil)
	r.BeginStep(1, 2, "COPY go.mod .", CacheHit)
	r.EndStep(nil)
	r.BeginStep(2, 2, "RUN go build ./...", CacheMiss)
	end := r.Phase("snapshot")
	end(nil)
	if runErr != nil {
		r.EndPlatform(runErr)
		return
	}
	r.EndStep(nil)
	r.BeginStage(1, 2, "")
	r.StageReused()
	r.EndStage(nil)
	r.EndPlatform(nil)
	r.Phase("push")(nil)
}

func TestSummary(t *testing.T) {
	r, _, _ := newTestRecorder(t, &logrus.TextFormatter{DisableColors: true})
	build(r, nil)
	r.Finish(nil)

	s := r.Summary()
	if len(s.Stages) != 2 {
		t.Fatalf("got %d stages, want 2", len(s.Stages))
	}
	if s.CacheHit != 1 || s.CacheMis != 1 {
		t.Errorf("cache hits/misses = %d/%d, want 1/1", s.CacheHit, s.CacheMis)
	}
	steps := s.Stages[0].Steps
	if len(steps) != 2 || steps[0].Cache != "hit" || steps[1].Cache != "miss" {
		t.Fatalf("steps = %+v", steps)
	}
	if steps[1].Seconds <= 0 || len(steps[1].Phases) != 1 || steps[1].Phases[0].Name != "snapshot" {
		t.Errorf("second step = %+v, want a time and a snapshot phase", steps[1])
	}
	if !s.Stages[1].Reused {
		t.Error("second stage is not marked reused")
	}
	if len(s.Phases) != 1 || s.Phases[0].Name != "push" {
		t.Errorf("build phases = %+v, want push", s.Phases)
	}

	var table bytes.Buffer
	if err := s.WriteTable(&table); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"STAGE", "0 builder", "1/2", "COPY go.mod .", "2/2", "RUN go build ./...", "miss",
		"(files taken from the cache)", "push: ", "Time spent snapshotting: 1s",
		"Layer cache: 1 hit(s), 1 miss(es)", "Build succeeded in",
	} {
		if !strings.Contains(table.String(), want) {
			t.Errorf("table has no %q:\n%s", want, table.String())
		}
	}

	var js bytes.Buffer
	if err := s.WriteJSON(&js); err != nil {
		t.Fatal(err)
	}
	var back Summary
	if err := json.Unmarshal(js.Bytes(), &back); err != nil {
		t.Fatal(err)
	}
	if back.Stages[0].Steps[1].Instruction != "RUN go build ./..." {
		t.Errorf("JSON round trip lost the instruction: %s", js.String())
	}
}

func TestSummaryOfFailedBuild(t *testing.T) {
	r, _, _ := newTestRecorder(t, &logrus.TextFormatter{DisableColors: true})
	err := errors.New("exit status 2")
	build(r, err)
	r.Finish(err)
	s := r.Summary()
	if s.Error == "" || s.Stages[0].Steps[1].Error == "" {
		t.Errorf("failure not recorded: %+v", s)
	}
	var table bytes.Buffer
	if err := s.WriteTable(&table); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(table.String(), "FAILED") || !strings.Contains(table.String(), "Build failed in") {
		t.Errorf("table does not show the failure:\n%s", table.String())
	}
}

func TestStepLogText(t *testing.T) {
	r, out, _ := newTestRecorder(t, &logrus.TextFormatter{DisableColors: true})
	build(r, nil)
	for _, want := range []string{
		`[stage 1/2 builder] STEP 1/2: COPY go.mod . (cached)`,
		`[stage 1/2 builder] STEP 2/2: RUN go build ./...`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("log has no %q:\n%s", want, out.String())
		}
	}
}

// TestStepLogJSON checks that the message of a step in JSON logs is still
// the bare instruction, and that the step is in fields.
func TestStepLogJSON(t *testing.T) {
	r, out, _ := newTestRecorder(t, &logrus.JSONFormatter{})
	build(r, nil)
	var found bool
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("bad JSON log line %q: %v", line, err)
		}
		if entry["msg"] == "RUN go build ./..." {
			found = true
			if entry["step"] != 2.0 || entry["steps"] != 2.0 || entry["stage"] != 0.0 || entry["cache"] != "miss" {
				t.Errorf("fields of the step = %v", entry)
			}
		}
	}
	if !found {
		t.Errorf("no log entry for the step:\n%s", out.String())
	}
}

func TestSpans(t *testing.T) {
	r, _, spans := newTestRecorder(t, &logrus.TextFormatter{DisableColors: true})
	build(r, nil)
	r.Finish(nil)

	byName := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range spans.Ended() {
		byName[s.Name()] = s
	}
	parentOf := func(child, parent string) {
		t.Helper()
		c, ok := byName[child]
		if !ok {
			t.Fatalf("no span %q; have %v", child, byName)
		}
		p, ok := byName[parent]
		if !ok {
			t.Fatalf("no span %q", parent)
		}
		if c.Parent().SpanID() != p.SpanContext().SpanID() {
			t.Errorf("parent of %q is not %q", child, parent)
		}
	}
	parentOf("stage 1/2 builder", "platform linux/amd64")
	parentOf("cache lookup", "stage 1/2 builder")
	parentOf("RUN go build ./...", "stage 1/2 builder")
	parentOf("snapshot", "RUN go build ./...")
	parentOf("stage 2/2", "platform linux/amd64")
	if len(spans.Started()) != len(spans.Ended()) {
		t.Errorf("%d spans started, %d ended", len(spans.Started()), len(spans.Ended()))
	}
}
