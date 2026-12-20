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
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"
)

// Summary is what a run did, in the form written by --build-summary-file.
type Summary struct {
	Seconds  float64        `json:"seconds"`
	Error    string         `json:"error,omitempty"`
	Stages   []StageSummary `json:"stages"`
	Phases   []PhaseSummary `json:"phases,omitempty"`
	CacheHit int            `json:"cacheHits"`
	CacheMis int            `json:"cacheMisses"`
}

// StageSummary is one stage of a Summary.
type StageSummary struct {
	Platform string         `json:"platform,omitempty"`
	Index    int            `json:"index"`
	Name     string         `json:"name,omitempty"`
	Reused   bool           `json:"reused,omitempty"`
	Seconds  float64        `json:"seconds"`
	Error    string         `json:"error,omitempty"`
	Steps    []StepSummary  `json:"steps"`
	Phases   []PhaseSummary `json:"phases,omitempty"`
}

// StepSummary is one step of a StageSummary.
type StepSummary struct {
	Number      int            `json:"number"`
	Total       int            `json:"total"`
	Instruction string         `json:"instruction"`
	Cache       string         `json:"cache"`
	Seconds     float64        `json:"seconds"`
	Error       string         `json:"error,omitempty"`
	Phases      []PhaseSummary `json:"phases,omitempty"`
}

// PhaseSummary is a phase of a Summary.
type PhaseSummary struct {
	Name    string  `json:"name"`
	Seconds float64 `json:"seconds"`
	Error   string  `json:"error,omitempty"`
}

// Summary returns what the run did so far.
func (r *Recorder) Summary() Summary {
	r.mu.Lock()
	defer r.mu.Unlock()
	end := r.end
	if end.IsZero() {
		end = r.now()
	}
	s := Summary{Seconds: seconds(end.Sub(r.start)), Error: errString(r.err), Phases: phaseSummaries(r.phases)}
	for _, st := range r.stages {
		ss := StageSummary{
			Platform: st.Platform, Index: st.Index, Name: st.Name, Reused: st.Reused,
			Seconds: seconds(st.Duration), Error: errString(st.Err), Phases: phaseSummaries(st.Phases),
			Steps: []StepSummary{},
		}
		for _, step := range st.Steps {
			switch step.Cache {
			case CacheHit:
				s.CacheHit++
			case CacheMiss:
				s.CacheMis++
			}
			ss.Steps = append(ss.Steps, StepSummary{
				Number: step.Number, Total: step.Total, Instruction: step.Instruction,
				Cache: string(step.Cache), Seconds: seconds(step.Duration), Error: errString(step.Err),
				Phases: phaseSummaries(step.Phases),
			})
		}
		s.Stages = append(s.Stages, ss)
	}
	return s
}

// WriteJSON writes the summary as JSON.
func (s Summary) WriteJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(s)
}

// minPhaseSeconds is the time below which a successful phase of the whole
// build is left out of the table (it stays in the JSON summary).
const minPhaseSeconds = 0.01

// maxInstruction is the width past which instructions are cut in the table.
const maxInstruction = 60

// WriteTable writes the summary as a table, one line per step.
func (s Summary) WriteTable(w io.Writer) error {
	platforms := map[string]bool{}
	for _, st := range s.Stages {
		platforms[st.Platform] = true
	}
	showPlatform := len(platforms) > 1

	var b strings.Builder
	b.WriteString("Build summary\n")
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	if showPlatform {
		fmt.Fprint(tw, "PLATFORM\t")
	}
	fmt.Fprintln(tw, "STAGE\tSTEP\tINSTRUCTION\tCACHE\tTIME")
	var snapshot, unpack float64
	for _, st := range s.Stages {
		stage := fmt.Sprintf("%d", st.Index)
		if st.Name != "" {
			stage += " " + st.Name
		}
		for _, p := range st.Phases {
			switch {
			case strings.HasPrefix(p.Name, "snapshot"):
				snapshot += p.Seconds
			case p.Name == "unpack base filesystem":
				unpack += p.Seconds
			}
		}
		if st.Reused {
			if showPlatform {
				fmt.Fprintf(tw, "%s\t", st.Platform)
			}
			fmt.Fprintf(tw, "%s\t-\t(files taken from the cache)\thit\t%s\n", stage, formatSeconds(st.Seconds))
			continue
		}
		if len(st.Steps) == 0 {
			if showPlatform {
				fmt.Fprintf(tw, "%s\t", st.Platform)
			}
			fmt.Fprintf(tw, "%s\t-\t(no instructions)\t-\t%s\n", stage, formatSeconds(st.Seconds))
			continue
		}
		for i, step := range st.Steps {
			for _, p := range step.Phases {
				if strings.HasPrefix(p.Name, "snapshot") {
					snapshot += p.Seconds
				}
			}
			label, plat := "", ""
			if i == 0 {
				label, plat = stage, st.Platform
			}
			if showPlatform {
				fmt.Fprintf(tw, "%s\t", plat)
			}
			t := formatSeconds(step.Seconds)
			if step.Error != "" {
				t += " FAILED"
			}
			fmt.Fprintf(tw, "%s\t%d/%d\t%s\t%s\t%s\n", label, step.Number, step.Total,
				truncate(step.Instruction, maxInstruction), step.Cache, t)
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, p := range s.Phases {
		if p.Error == "" && p.Seconds < minPhaseSeconds {
			continue
		}
		line := fmt.Sprintf("%s: %s", p.Name, formatSeconds(p.Seconds))
		if p.Error != "" {
			line += " FAILED"
		}
		b.WriteString(line + "\n")
	}
	if unpack > 0 {
		fmt.Fprintf(&b, "Time spent unpacking base images: %s\n", formatSeconds(unpack))
	}
	if snapshot > 0 {
		fmt.Fprintf(&b, "Time spent snapshotting: %s\n", formatSeconds(snapshot))
	}
	if s.CacheHit+s.CacheMis > 0 {
		fmt.Fprintf(&b, "Layer cache: %d hit(s), %d miss(es)\n", s.CacheHit, s.CacheMis)
	}
	status := "succeeded"
	if s.Error != "" {
		status = "failed"
	}
	fmt.Fprintf(&b, "Build %s in %s\n", status, formatSeconds(s.Seconds))
	_, err := io.WriteString(w, b.String())
	return err
}

func phaseSummaries(phases []Phase) []PhaseSummary {
	var out []PhaseSummary
	for _, p := range phases {
		out = append(out, PhaseSummary{Name: p.Name, Seconds: seconds(p.Duration), Error: errString(p.Err)})
	}
	return out
}

func seconds(d time.Duration) float64 {
	return float64(d.Round(time.Millisecond)) / float64(time.Second)
}

func formatSeconds(s float64) string {
	return roundDuration(time.Duration(s * float64(time.Second))).String()
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func truncate(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return s[:n-3] + "..."
}
