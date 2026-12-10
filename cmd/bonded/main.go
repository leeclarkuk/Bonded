// Command bonded checks that an AI stack's data stays inside its
// DataBoundary, from the manifests alone.
//
//	bonded check -f ./manifests            # exit 2 if any path leaves a boundary
//	bonded check -f ./manifests -o json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/leeclarkuk/Bonded/api/v1alpha1"
	"github.com/leeclarkuk/Bonded/internal/check"
	"github.com/leeclarkuk/Bonded/internal/load"
)

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

const usage = "usage:\n  bonded check -f <file|dir> [-f ...] [-n namespace] [-o text|json] [--max N]"

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "check" {
		fmt.Fprintln(stderr, usage)
		return 1
	}
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var files multi
	fs.Var(&files, "f", "manifest file or directory (repeatable)")
	ns := fs.String("n", "default", "namespace for namespaced objects that have none")
	out := fs.String("o", "text", "output format: text or json")
	limit := fs.Int("max", 5, "findings shown per boundary in text output (0 for all)")
	if err := fs.Parse(args[1:]); err != nil {
		return 1
	}
	in, err := load.Files(files, *ns)
	if err != nil {
		fmt.Fprintln(stderr, "bonded:", err)
		return 1
	}
	rep := check.Run(in)
	switch *out {
	case "json":
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintln(stderr, "bonded:", err)
			return 1
		}
	case "text":
		text(stdout, stderr, rep, *limit)
	default:
		fmt.Fprintf(stderr, "bonded: unknown output %q\n", *out)
		return 1
	}
	if rep.Failed() {
		return 2
	}
	return 0
}

func text(w, ew io.Writer, rep *check.Report, limit int) {
	for _, wn := range rep.Warnings {
		fmt.Fprintln(ew, "warning:", wn)
	}
	if len(rep.Boundaries) == 0 {
		fmt.Fprintln(w, "no DataBoundaries found")
		return
	}
	for _, b := range rep.Boundaries {
		var failing, excepted []v1alpha1.Finding
		for _, f := range b.Findings {
			if f.Kind == v1alpha1.FindingExcepted {
				excepted = append(excepted, f)
			} else {
				failing = append(failing, f)
			}
		}
		if b.Inside {
			fmt.Fprintf(w, "✓ %s keeps its data in %s (%d workload(s) followed", b.Boundary, b.Regions, b.Workloads)
			if len(excepted) > 0 {
				fmt.Fprintf(w, ", %d exception(s)", len(excepted))
			}
			fmt.Fprintln(w, ")")
		} else {
			fmt.Fprintf(w, "✗ %s", b.Boundary)
			if b.Description != "" {
				fmt.Fprintf(w, " %q", b.Description)
			}
			egress := 0
			for _, f := range failing {
				if f.Kind == v1alpha1.FindingEgress {
					egress++
				}
			}
			var parts []string
			if egress > 0 {
				parts = append(parts, fmt.Sprintf("%d path(s) leave %s", egress, b.Regions))
			}
			if n := len(failing) - egress; n > 0 {
				parts = append(parts, fmt.Sprintf("%d can't be placed", n))
			}
			fmt.Fprintf(w, ": %s\n", strings.Join(parts, ", "))
		}
		for i, f := range append(failing, excepted...) {
			if limit > 0 && i == limit {
				fmt.Fprintf(w, "    … and %d more (use --max 0 or -o json)\n", len(failing)+len(excepted)-limit)
				break
			}
			fmt.Fprintf(w, "  %-10s %s\n", f.Kind, f.Summary)
			if f.Reason != "" {
				fmt.Fprintf(w, "             accepted: %s\n", f.Reason)
			}
			word := "via"
			if f.Kind == v1alpha1.FindingUnresolved {
				word = "at "
			}
			fmt.Fprintf(w, "             %s %s\n", word, strings.Join(f.Path, " → "))
		}
	}
}
