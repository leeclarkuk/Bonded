// Command bonded checks that an AI stack's data stays inside its
// DataBoundary, from the manifests alone.
//
//	bonded check -f ./manifests            # exit 2 if any path leaves a boundary
//	bonded check -f ./manifests -o json
//	bonded check --live                    # the current kubeconfig context
//	bonded controller                      # status, and the admission webhook
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/leeclarkuk/Bonded/api/v1alpha1"
	"github.com/leeclarkuk/Bonded/internal/check"
	"github.com/leeclarkuk/Bonded/internal/load"
	"github.com/leeclarkuk/Bonded/internal/version"
)

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

const usage = `usage:
  bonded check -f <file|dir> [-f ...] [-n namespace] [-o text|json] [--max N]
  bonded check --live [--kubeconfig file] [--context name] [-o text|json] [--max N]
  bonded controller [--kubeconfig file] [--context name] [--in-cluster] [--resync 30s] [--webhook-addr :9443] [--cert-dir /certs]
  bonded version`

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "controller" {
		return runController(args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "version" {
		fmt.Fprintln(stdout, version.String())
		return 0
	}
	if len(args) == 0 || args[0] != "check" {
		fmt.Fprintln(stderr, usage)
		return 1
	}
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var files multi
	fs.Var(&files, "f", "manifest or Terraform file, or a directory of them (repeatable)")
	ns := fs.String("n", "default", "namespace for namespaced objects that have none")
	out := fs.String("o", "text", "output format: text or json")
	limit := fs.Int("max", 5, "findings shown per boundary in text output (0 for all)")
	live := fs.Bool("live", false, "read the cluster instead of files")
	var cl cluster
	cl.flags(fs)
	if err := fs.Parse(args[1:]); err != nil {
		return 1
	}
	var in *load.Input
	var err error
	if *live {
		if len(files) > 0 {
			fmt.Fprintln(stderr, "bonded: --live and -f don't go together")
			return 1
		}
		in, err = liveInput(cl)
	} else {
		in, err = load.Files(files, *ns)
	}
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
		var failing, excepted, open []v1alpha1.Finding
		for _, f := range b.Findings {
			switch {
			case check.Fails(b, f):
				failing = append(failing, f)
			case f.Kind == v1alpha1.FindingExcepted:
				excepted = append(excepted, f)
			default:
				open = append(open, f)
			}
		}
		count := func(kind string) int {
			n := 0
			for _, f := range failing {
				if f.Kind == kind {
					n++
				}
			}
			return n
		}
		if b.Inside {
			fmt.Fprintf(w, "✓ %s keeps its data in %s (%d workload(s) followed", b.Boundary, b.Regions, b.Workloads)
			if len(excepted) > 0 {
				fmt.Fprintf(w, ", %d exception(s)", len(excepted))
			}
			if len(b.Blocked) > 0 {
				fmt.Fprintf(w, ", %d flow(s) blocked by egress policy", len(b.Blocked))
			}
			if len(open) > 0 {
				fmt.Fprintf(w, ", %d with open egress", len(open))
			}
			fmt.Fprintln(w, ")")
		} else {
			fmt.Fprintf(w, "✗ %s", b.Boundary)
			if b.Description != "" {
				fmt.Fprintf(w, " %q", b.Description)
			}
			var parts []string
			if n := count(v1alpha1.FindingEgress); n > 0 {
				parts = append(parts, fmt.Sprintf("%d path(s) leave %s", n, b.Regions))
			}
			if n := count(v1alpha1.FindingUnresolved); n > 0 {
				parts = append(parts, fmt.Sprintf("%d can't be placed", n))
			}
			if n := count(v1alpha1.FindingOpenEgress); n > 0 {
				parts = append(parts, fmt.Sprintf("%d workload(s) have open egress", n))
			}
			fmt.Fprintf(w, ": %s\n", strings.Join(parts, ", "))
		}
		all := append(append(failing, excepted...), open...)
		for i, f := range all {
			if limit > 0 && i == limit {
				fmt.Fprintf(w, "    … and %d more (use --max 0 or -o json)\n", len(all)-limit)
				break
			}
			fmt.Fprintf(w, "  %-10s %s\n", f.Kind, f.Summary)
			if f.Reason != "" {
				fmt.Fprintf(w, "             accepted: %s\n", f.Reason)
			}
			if f.Kind == v1alpha1.FindingOpenEgress {
				continue
			}
			word := "via"
			if f.Kind == v1alpha1.FindingUnresolved {
				word = "at "
			}
			fmt.Fprintf(w, "             %s %s\n", word, strings.Join(f.Path, " → "))
		}
	}
}

func liveInput(cl cluster) (*load.Input, error) {
	dyn, disc, err := cl.clients()
	if err != nil {
		return nil, err
	}
	res, err := load.Resources(disc)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	snap, err := load.Live(ctx, dyn, res)
	if err != nil {
		return nil, err
	}
	return snap.Input(), nil
}
