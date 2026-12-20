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

// Package progress follows a build as it runs: it logs each step as
// "STEP n/m" with its cache status and time, keeps a record of every stage,
// step and phase (unpacking, snapshotting, pushing...) for the summary that
// is printed at the end, and opens an OpenTelemetry span for each of them.
//
// Builds run one at a time (platforms are built one after the other), so a
// Recorder keeps a single current stage and step.
package progress

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/suhdev/kaniko/pkg/tracing"
)

// CacheStatus says where the layer of a step came from.
type CacheStatus string

const (
	// CacheHit means the layer was taken from the layer cache.
	CacheHit CacheStatus = "hit"
	// CacheMiss means the layer cache was searched and the step was run.
	CacheMiss CacheStatus = "miss"
	// CacheNone means the cache does not apply: caching is off, or the
	// step only changes the image config.
	CacheNone CacheStatus = "-"
)

// Phase is a timed piece of work that is not a step, such as unpacking the
// base image, taking a snapshot or pushing.
type Phase struct {
	Name     string
	Duration time.Duration
	Err      error
}

// Step is one instruction of a stage.
type Step struct {
	Number      int
	Total       int
	Instruction string
	Cache       CacheStatus
	Duration    time.Duration
	Phases      []Phase
	Err         error

	start time.Time
	ctx   context.Context
	span  trace.Span
}

// Stage is one stage of the Dockerfile, built for one platform.
type Stage struct {
	Platform string
	Index    int
	Total    int
	Name     string
	// Reused is set when the files the later stages need were taken from
	// the cache, so that the stage was not built.
	Reused   bool
	Steps    []*Step
	Phases   []Phase
	Duration time.Duration
	Err      error

	start time.Time
	ctx   context.Context
	span  trace.Span
}

// Recorder follows one run of the executor. Its zero value is not usable:
// make one with New.
type Recorder struct {
	mu       sync.Mutex
	ctx      context.Context
	start    time.Time
	platform string
	platCtx  context.Context
	platSpan trace.Span
	stages   []*Stage
	stage    *Stage
	step     *Step
	phases   []Phase
	err      error
	end      time.Time
	now      func() time.Time
	log      logrus.FieldLogger
}

// New returns a Recorder whose spans are children of ctx.
func New(ctx context.Context) *Recorder {
	return &Recorder{ctx: ctx, start: time.Now(), now: time.Now, log: logrus.StandardLogger()}
}

// Default is the Recorder of the executor. The executor replaces it with
// SetDefault when it starts, so that every span has the build span as
// parent.
var Default = New(context.Background())

var defaultMu sync.Mutex

// SetDefault makes r the Recorder that Current returns.
func SetDefault(r *Recorder) {
	defaultMu.Lock()
	defer defaultMu.Unlock()
	Default = r
}

// Current returns the Recorder that the build reports to.
func Current() *Recorder {
	defaultMu.Lock()
	defer defaultMu.Unlock()
	return Default
}

// Context returns the context of the innermost scope that is open: the
// current step, stage or platform, or the build.
func (r *Recorder) Context() context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.innermostCtx()
}

func (r *Recorder) innermostCtx() context.Context {
	switch {
	case r.step != nil:
		return r.step.ctx
	case r.stage != nil:
		return r.stage.ctx
	case r.platCtx != nil:
		return r.platCtx
	default:
		return r.ctx
	}
}

// BeginPlatform starts the build for platform.
func (r *Recorder) BeginPlatform(platform string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.platform = platform
	r.platCtx, r.platSpan = tracing.Start(r.ctx, "platform "+platform, attribute.String("kaniko.platform", platform))
}

// EndPlatform ends the build for the current platform.
func (r *Recorder) EndPlatform(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeStep(err)
	r.closeStage(err)
	if r.platSpan != nil {
		tracing.End(r.platSpan, err)
	}
	r.platCtx, r.platSpan = nil, nil
}

// BeginStage starts stage index (counted from 0) of total.
func (r *Recorder) BeginStage(index, total int, name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeStep(nil)
	r.closeStage(nil)
	s := &Stage{Platform: r.platform, Index: index, Total: total, Name: name, start: r.now()}
	parent := r.platCtx
	if parent == nil {
		parent = r.ctx
	}
	s.ctx, s.span = tracing.Start(parent, stageLabel(s),
		attribute.Int("kaniko.stage.index", index),
		attribute.String("kaniko.stage.name", name),
		attribute.String("kaniko.platform", r.platform))
	r.stages = append(r.stages, s)
	r.stage = s
}

// StageReused marks the current stage as taken from the cache.
func (r *Recorder) StageReused() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stage != nil {
		r.stage.Reused = true
		r.stage.span.SetAttributes(attribute.Bool("kaniko.stage.reused", true))
	}
}

// EndStage ends the current stage.
func (r *Recorder) EndStage(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeStep(err)
	r.closeStage(err)
}

func (r *Recorder) closeStage(err error) {
	s := r.stage
	if s == nil {
		return
	}
	s.Duration = r.now().Sub(s.start)
	s.Err = err
	tracing.End(s.span, err)
	r.stage = nil
}

// BeginStep starts step number (counted from 1) of total in the current
// stage, and logs it.
func (r *Recorder) BeginStep(number, total int, instruction string, cache CacheStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeStep(nil)
	st := &Step{Number: number, Total: total, Instruction: instruction, Cache: cache, start: r.now()}
	parent, label := r.ctx, ""
	if r.stage != nil {
		parent = r.stage.ctx
		r.stage.Steps = append(r.stage.Steps, st)
		label = stageLabel(r.stage)
	}
	st.ctx, st.span = tracing.Start(parent, instruction,
		attribute.Int("kaniko.step.number", number),
		attribute.Int("kaniko.step.total", total),
		attribute.String("kaniko.step.cache", string(cache)))
	r.step = st

	fields := logrus.Fields{"step": number, "steps": total}
	if r.stage != nil {
		fields["stage"] = r.stage.Index
	}
	if cache != CacheNone {
		fields["cache"] = string(cache)
	}
	if isJSON() {
		// The message stays the instruction, as it was before steps were
		// numbered, so that JSON consumers keep working.
		r.log.WithFields(fields).Info(instruction)
		return
	}
	msg := fmt.Sprintf("[%s] STEP %d/%d: %s", label, number, total, instruction)
	if label == "" {
		msg = fmt.Sprintf("STEP %d/%d: %s", number, total, instruction)
	}
	if cache == CacheHit {
		msg += " (cached)"
	}
	r.log.Info(msg)
}

// EndStep ends the current step, and logs how long it took.
func (r *Recorder) EndStep(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeStep(err)
}

func (r *Recorder) closeStep(err error) {
	st := r.step
	if st == nil {
		return
	}
	st.Duration = r.now().Sub(st.start)
	st.Err = err
	tracing.End(st.span, err)
	r.step = nil
	if err == nil {
		r.log.WithFields(logrus.Fields{"step": st.Number, "steps": st.Total, "duration": st.Duration.Seconds()}).
			Debugf("STEP %d/%d done in %s", st.Number, st.Total, roundDuration(st.Duration))
	}
}

// Phase starts a phase named name in the innermost scope that is open (a
// step, a stage, a platform or the build) and returns the function that
// ends it. Phases can run at the same time as each other, such as the
// pushes of cache layers.
func (r *Recorder) Phase(name string, attrs ...attribute.KeyValue) func(error) {
	r.mu.Lock()
	step, stage := r.step, r.stage
	ctx := r.innermostCtx()
	start := r.now()
	r.mu.Unlock()
	_, span := tracing.Start(ctx, name, attrs...)
	return func(err error) {
		tracing.End(span, err)
		r.mu.Lock()
		defer r.mu.Unlock()
		p := Phase{Name: name, Duration: r.now().Sub(start), Err: err}
		switch {
		case step != nil:
			step.Phases = append(step.Phases, p)
		case stage != nil:
			stage.Phases = append(stage.Phases, p)
		default:
			r.phases = append(r.phases, p)
		}
	}
}

// Finish records the end of the run and the error it ended with, if any.
func (r *Recorder) Finish(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeStep(err)
	r.closeStage(err)
	if r.platSpan != nil {
		tracing.End(r.platSpan, err)
		r.platCtx, r.platSpan = nil, nil
	}
	r.err = err
	r.end = r.now()
}

func stageLabel(s *Stage) string {
	label := fmt.Sprintf("stage %d/%d", s.Index+1, s.Total)
	if s.Name != "" {
		label += " " + s.Name
	}
	return label
}

func isJSON() bool {
	_, ok := logrus.StandardLogger().Formatter.(*logrus.JSONFormatter)
	return ok
}

func roundDuration(d time.Duration) time.Duration {
	switch {
	case d >= time.Second:
		return d.Round(100 * time.Millisecond)
	case d >= time.Millisecond:
		return d.Round(time.Millisecond)
	default:
		return d
	}
}
