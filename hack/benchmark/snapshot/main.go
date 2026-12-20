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

// Command snapshot benchmarks kaniko's filesystem snapshotting on a
// synthetic corpus: many small files laid out like node_modules, a set of
// medium files like an apt install, and a few large files. It reports the
// duration and peak RSS of each phase of a build:
//
//	init         the scan of the base image after it is unpacked
//	no-change    a snapshot after a RUN that changed nothing
//	small-change a snapshot after a RUN that rewrote 1% of the files
//	npm-install  a snapshot after a RUN that added a new package tree
//
// Usage:
//
//	go run ./hack/benchmark/snapshot [-files 100000] [-mode full] [-out results.json]
//	go run ./hack/benchmark/snapshot show results.json
//	go run ./hack/benchmark/snapshot compare base.json head.json
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"strconv"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/suhdev/kaniko/pkg/config"
	"github.com/suhdev/kaniko/pkg/snapshot"
)

var profile *os.File

// Result is the measurement of one phase.
type Result struct {
	Phase      string  `json:"phase"`
	Mode       string  `json:"mode"`
	Files      int     `json:"files"`
	Seconds    float64 `json:"seconds"`
	PeakRSSMiB float64 `json:"peak_rss_mib"`
	HeapMiB    float64 `json:"heap_mib"`
}

// Report is what the benchmark writes.
type Report struct {
	GoVersion string   `json:"go_version"`
	CPUs      int      `json:"cpus"`
	Results   []Result `json:"results"`
}

func main() {
	if len(os.Args) == 3 && os.Args[1] == "show" {
		var r Report
		b, err := os.ReadFile(os.Args[2])
		check(err)
		check(json.Unmarshal(b, &r))
		printTable(os.Stdout, r.Results, nil)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "compare" {
		if len(os.Args) != 4 {
			fatalf("usage: %s compare base.json head.json", os.Args[0])
		}
		compare(os.Args[2], os.Args[3])
		return
	}
	files := flag.Int("files", 100000, "number of small files in the corpus")
	modes := flag.String("mode", "full,redo,time", "comma separated snapshot modes")
	out := flag.String("out", "", "write JSON results to this file")
	dir := flag.String("dir", "", "directory for the corpus (default: a temporary directory)")
	cpuProfile := flag.String("cpuprofile", "", "write a CPU profile of the snapshot phases to this file")
	flag.Parse()
	if *cpuProfile != "" {
		f, err := os.Create(*cpuProfile)
		check(err)
		profile = f
	}
	logrus.SetLevel(logrus.WarnLevel)

	report := Report{GoVersion: runtime.Version(), CPUs: runtime.NumCPU()}
	for _, mode := range strings.Split(*modes, ",") {
		report.Results = append(report.Results, run(mode, *files, *dir)...)
	}
	printTable(os.Stdout, report.Results, nil)
	if *out != "" {
		b, err := json.MarshalIndent(report, "", "  ")
		check(err)
		check(os.MkdirAll(filepath.Dir(*out), 0o755))
		check(os.WriteFile(*out, b, 0o644))
	}
}

func run(mode string, files int, parent string) []Result {
	root, err := os.MkdirTemp(parent, "kaniko-bench-root-")
	check(err)
	defer os.RemoveAll(root)
	scratch, err := os.MkdirTemp(parent, "kaniko-bench-out-")
	check(err)
	defer os.RemoveAll(scratch)
	config.RootDir = root
	config.KanikoDir = scratch

	rng := rand.New(rand.NewPCG(1, 2))
	all := makeCorpus(root, files, rng)

	m, err := snapshot.ParseMode(mode)
	check(err)
	s := snapshot.NewSnapshotter(snapshot.NewLayeredMap(m), root)

	var results []Result
	measure := func(phase string, prepare func(), snap func() error) {
		if prepare != nil {
			prepare()
		}
		runtime.GC()
		debug.FreeOSMemory()
		resetPeakRSS()
		if profile != nil {
			check(pprof.StartCPUProfile(profile))
		}
		start := time.Now()
		check(snap())
		elapsed := time.Since(start)
		if profile != nil {
			pprof.StopCPUProfile()
			profile = nil // profile the first phase of the first mode only
		}
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		results = append(results, Result{
			Phase:      phase,
			Mode:       mode,
			Files:      len(all),
			Seconds:    elapsed.Seconds(),
			PeakRSSMiB: peakRSSMiB(),
			HeapMiB:    float64(ms.HeapInuse) / (1 << 20),
		})
	}
	takeFS := func() error {
		p, err := s.TakeSnapshotFS()
		if err == nil {
			err = os.Remove(p)
		}
		return err
	}

	measure("init", nil, s.Init)
	measure("no-change", nil, takeFS)
	measure("small-change", func() {
		for i := 0; i < len(all)/100; i++ {
			p := all[rng.IntN(len(all))]
			check(os.WriteFile(p, randomBytes(rng, 512), 0o644))
		}
	}, takeFS)
	measure("npm-install", func() {
		all = append(all, makeTree(filepath.Join(root, "usr/lib/node_modules/added"), files/10, rng)...)
	}, takeFS)
	return results
}

// makeCorpus creates the base image filesystem and returns its files.
func makeCorpus(root string, files int, rng *rand.Rand) []string {
	all := makeTree(filepath.Join(root, "app/node_modules"), files, rng)
	// An apt-like install: fewer, bigger files.
	for i := range max(files/50, 10) {
		p := filepath.Join(root, "usr/lib/x86_64-linux-gnu", fmt.Sprintf("lib%d.so", i))
		check(os.MkdirAll(filepath.Dir(p), 0o755))
		check(os.WriteFile(p, randomBytes(rng, 64*1024+rng.IntN(256*1024)), 0o755))
		all = append(all, p)
	}
	// A few large files.
	for i := range 4 {
		p := filepath.Join(root, "opt/data", fmt.Sprintf("blob%d", i))
		check(os.MkdirAll(filepath.Dir(p), 0o755))
		check(os.WriteFile(p, randomBytes(rng, 32<<20), 0o644))
		all = append(all, p)
	}
	return all
}

// makeTree creates n small files in a node_modules-like tree.
func makeTree(base string, n int, rng *rand.Rand) []string {
	var out []string
	for i := 0; i < n; i++ {
		dir := filepath.Join(base, fmt.Sprintf("pkg%d", i/40), "lib", fmt.Sprintf("d%d", i%3))
		if i%40 == 0 || i%40 == 1 || i%40 == 2 {
			check(os.MkdirAll(dir, 0o755))
		}
		p := filepath.Join(dir, fmt.Sprintf("f%d.js", i))
		check(os.WriteFile(p, randomBytes(rng, 200+rng.IntN(4000)), 0o644))
		out = append(out, p)
	}
	return out
}

func randomBytes(rng *rand.Rand, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('a' + rng.IntN(26))
	}
	return b
}

// resetPeakRSS resets VmHWM so that the next reading covers one phase.
func resetPeakRSS() {
	_ = os.WriteFile("/proc/self/clear_refs", []byte("5"), 0)
}

func peakRSSMiB() float64 {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "VmHWM:"); ok {
			kb, _ := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "kB")), 64)
			return kb / 1024
		}
	}
	return 0
}

func compare(basePath, headPath string) {
	var base, head Report
	for path, r := range map[string]*Report{basePath: &base, headPath: &head} {
		b, err := os.ReadFile(path)
		check(err)
		check(json.Unmarshal(b, r))
	}
	baseline := map[string]Result{}
	for _, r := range base.Results {
		baseline[r.Mode+"/"+r.Phase] = r
	}
	printTable(os.Stdout, head.Results, baseline)
}

func printTable(w *os.File, results []Result, baseline map[string]Result) {
	if baseline == nil {
		fmt.Fprintln(w, "| mode | phase | files | time (s) | peak RSS (MiB) | heap (MiB) |")
		fmt.Fprintln(w, "|---|---|---:|---:|---:|---:|")
		for _, r := range results {
			fmt.Fprintf(w, "| %s | %s | %d | %.2f | %.0f | %.0f |\n", r.Mode, r.Phase, r.Files, r.Seconds, r.PeakRSSMiB, r.HeapMiB)
		}
		return
	}
	fmt.Fprintln(w, "| mode | phase | files | time (s) base → head | peak RSS (MiB) base → head |")
	fmt.Fprintln(w, "|---|---|---:|---:|---:|")
	for _, r := range results {
		b, ok := baseline[r.Mode+"/"+r.Phase]
		if !ok {
			fmt.Fprintf(w, "| %s | %s | %d | %.2f | %.0f |\n", r.Mode, r.Phase, r.Files, r.Seconds, r.PeakRSSMiB)
			continue
		}
		fmt.Fprintf(w, "| %s | %s | %d | %.2f → %.2f (%s) | %.0f → %.0f (%s) |\n", r.Mode, r.Phase, r.Files,
			b.Seconds, r.Seconds, ratio(b.Seconds, r.Seconds), b.PeakRSSMiB, r.PeakRSSMiB, ratio(b.PeakRSSMiB, r.PeakRSSMiB))
	}
}

func ratio(base, head float64) string {
	if head == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.1fx", base/head)
}

func check(err error) {
	if err != nil {
		fatalf("%v", err)
	}
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
