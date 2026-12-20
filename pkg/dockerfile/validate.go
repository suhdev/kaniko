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

package dockerfile

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"github.com/moby/buildkit/frontend/dockerfile/parser"
	"github.com/sirupsen/logrus"

	"github.com/suhdev/kaniko/pkg/util"
)

// Severity says how kaniko reacts to a Dockerfile feature it does not fully implement.
type Severity int

const (
	// SeverityWarning features are ignored with a warning. The resulting image
	// still works but may differ from a BuildKit build (for example it is larger).
	SeverityWarning Severity = iota
	// SeverityError features fail the build unless --allow-unsupported-features is set,
	// because ignoring them silently produces a wrong image.
	SeverityError
)

// UnsupportedFeature describes one use of a Dockerfile feature that kaniko does not implement.
type UnsupportedFeature struct {
	// Line is the 1-based line of the instruction in the Dockerfile, or 0 if unknown.
	Line int
	// Instruction is the instruction as written in the Dockerfile (first line only).
	Instruction string
	// Feature is a short name of the unsupported feature, such as "RUN --mount=type=secret".
	Feature  string
	Severity Severity
}

func (u UnsupportedFeature) String() string {
	loc := "Dockerfile"
	if u.Line > 0 {
		loc = fmt.Sprintf("Dockerfile:%d", u.Line)
	}
	return fmt.Sprintf("%s: %s is not supported by kaniko (in %q)", loc, u.Feature, u.Instruction)
}

// supportedSyntaxImages are the frontend images whose syntax kaniko implements.
// Any other "# syntax=" frontend can define entirely different semantics.
var supportedSyntaxImages = []string{
	"docker/dockerfile",
	"docker.io/docker/dockerfile",
	"docker.io/library/docker/dockerfile",
}

// FindUnsupportedFeatures returns every use of a parsed Dockerfile feature that
// kaniko does not implement. BuildKit's parser accepts these features, so without
// this check kaniko would silently drop them and produce an image that differs from
// a docker buildx build.
func FindUnsupportedFeatures(dockerfile []byte, stages []instructions.Stage) []UnsupportedFeature {
	var found []UnsupportedFeature

	if syntax, _, ranges, ok := parser.DetectSyntax(dockerfile); ok && !isSupportedSyntax(syntax) {
		line := 0
		if len(ranges) > 0 {
			line = ranges[0].Start.Line
		}
		found = append(found, UnsupportedFeature{
			Line:        line,
			Instruction: "# syntax=" + syntax,
			Feature:     "custom Dockerfile frontend " + syntax,
			Severity:    SeverityError,
		})
	}

	for _, stage := range stages {
		if stage.Platform != "" {
			found = append(found, UnsupportedFeature{
				Line:        firstLine(stage.Location),
				Instruction: stage.SourceCode,
				Feature:     "FROM --platform (kaniko builds every stage for the target platform)",
				Severity:    SeverityWarning,
			})
		}
		for _, cmd := range stage.Commands {
			found = append(found, unsupportedInCommand(cmd)...)
		}
	}
	return found
}

// FindUnsupportedInCommands is FindUnsupportedFeatures for loose commands, such as ONBUILD triggers.
func FindUnsupportedInCommands(cmds []instructions.Command) []UnsupportedFeature {
	var found []UnsupportedFeature
	for _, cmd := range cmds {
		found = append(found, unsupportedInCommand(cmd)...)
	}
	return found
}

func unsupportedInCommand(cmd instructions.Command) []UnsupportedFeature {
	var found []UnsupportedFeature
	add := func(feature string, severity Severity) {
		found = append(found, UnsupportedFeature{
			Line:        commandLine(cmd),
			Instruction: commandSource(cmd),
			Feature:     feature,
			Severity:    severity,
		})
	}

	switch c := cmd.(type) {
	case *instructions.RunCommand:
		// The Get* helpers of the buildkit package only work on commands produced by
		// its parser, which records every flag it saw in FlagsUsed.
		if slices.Contains(c.FlagsUsed, "mount") {
			// The parser defers reading mount options until variables are expanded.
			// Expanding with the identity function reads them as written.
			if err := c.Expand(func(word string) (string, error) { return word, nil }); err != nil {
				add("RUN --mount ("+err.Error()+")", SeverityError)
			}
			for _, m := range instructions.GetMounts(c) {
				if m.Type == instructions.MountTypeCache {
					add("RUN --mount=type=cache (the command runs without the cache, and its files are kept in the layer)", SeverityWarning)
					continue
				}
				add(fmt.Sprintf("RUN --mount=type=%s", m.Type), SeverityError)
			}
		}
		if slices.Contains(c.FlagsUsed, "security") && instructions.GetSecurity(c) == instructions.SecurityInsecure {
			add("RUN --security=insecure (kaniko has no entitlements to grant)", SeverityError)
		}
		if slices.Contains(c.FlagsUsed, "device") && len(instructions.GetDevices(c)) > 0 {
			add("RUN --device", SeverityError)
		}
		for _, f := range c.FlagsUsed {
			switch f {
			case "mount", "network", "security", "device":
			default:
				add("RUN --"+f, SeverityError)
			}
		}
		if len(c.Files) > 0 && !c.PrependShell {
			add("RUN heredoc in exec form", SeverityError)
		}
	case *instructions.CopyCommand:
		if c.From != "" && len(c.SourceContents) > 0 {
			add("COPY --from with a heredoc source", SeverityError)
		}
	case *instructions.AddCommand:
		if c.Checksum != "" {
			for _, src := range c.SourcePaths {
				if !isRemoteSource(src) {
					add("ADD --checksum with a local source "+src, SeverityError)
				}
			}
		}
	case *instructions.OnbuildCommand:
		if trigger, err := ParseCommands([]string{c.Expression}); err == nil {
			for _, t := range trigger {
				for _, u := range unsupportedInCommand(t) {
					u.Line = commandLine(cmd)
					u.Instruction = commandSource(cmd)
					found = append(found, u)
				}
			}
		}
	}
	return found
}

// ReportUnsupportedFeatures logs every feature and returns an error listing the
// ones that must fail the build, unless allow is true.
func ReportUnsupportedFeatures(found []UnsupportedFeature, allow bool) error {
	var errs []string
	for _, u := range found {
		if u.Severity == SeverityWarning || allow {
			logrus.Warnf("%s; ignoring it", u)
			continue
		}
		errs = append(errs, u.String())
	}
	if len(errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(errs, "\n") +
		"\nkaniko would build a different image than docker buildx; " +
		"pass --allow-unsupported-features to ignore these and build anyway")
}

func isSupportedSyntax(syntax string) bool {
	ref := syntax
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	// Strip a tag, but not a registry port.
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	return slices.Contains(supportedSyntaxImages, ref)
}

func isRemoteSource(src string) bool {
	return strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") || util.IsGitSource(src)
}

func firstLine(ranges []parser.Range) int {
	if len(ranges) == 0 {
		return 0
	}
	return ranges[0].Start.Line
}

func commandLine(cmd instructions.Command) int {
	if l, ok := cmd.(interface{ Location() []parser.Range }); ok {
		return firstLine(l.Location())
	}
	return 0
}

func commandSource(cmd instructions.Command) string {
	if s, ok := cmd.(fmt.Stringer); ok {
		return s.String()
	}
	return cmd.Name()
}
