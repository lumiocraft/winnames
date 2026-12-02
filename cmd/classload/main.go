// classload is a load and stress testing tool. One static binary.
package main

import (
	"fmt"
	"os"

	"github.com/lumiocraft/classload/internal/ci"
)

var version = "0.1.0-dev"

const usage = `classload - load and stress testing for systems you own

usage:
  classload run <test.yaml> [flags]     run a test (non-local targets need --yes <host> and an allowlist)
  classload plan <test.yaml>            validate and print the plan, send nothing
  classload mock [--listen addr] [--grpc addr]
                                      start the built-in local target
  classload check <url> [flags]         security and resilience checks for a target you own (L0/L1), exit 6 on findings
  classload serve [--listen addr]       live dashboard (127.0.0.1 by default)
  classload import <har|curl|openapi|postman> <input|-> [--base-url u]   make a test file from existing material
  classload record --target <origin> --out f.har     record traffic through a loopback proxy
  classload gate --summary run.json [--threshold m:expr] [--baseline b.json --regression m:stat:+10%] [--junit f.xml]
  classload runs save|list|show|pin|compare   local run history
  classload compare <run-ref-A> <run-ref-B>   same as runs compare (refs: id, prefix, latest, baseline)
  classload worker --listen addr [--cert c --key k]    serve a share of a test for "run --workers"
  classload worker gen --dir d                         make a token and certificate for a cluster
  classload version

Only test systems you own or have written permission to test.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "version", "--version", "-v":
		fmt.Println("classload", version)
	case "help", "--help", "-h":
		fmt.Print(usage)
	case "gate":
		os.Exit(ci.Gate(os.Args[2:], os.Stdout, os.Stderr))
	case "runs":
		os.Exit(ci.Runs(os.Args[2:], os.Stdout, os.Stderr))
	case "run":
		os.Exit(cmdRun(os.Args[2:], os.Stdout, os.Stderr))
	case "plan":
		os.Exit(cmdPlan(os.Args[2:], os.Stdout, os.Stderr))
	case "mock":
		os.Exit(cmdMock(os.Args[2:], os.Stdout, os.Stderr))
	case "compare":
		os.Exit(ci.Runs(append([]string{"compare"}, os.Args[2:]...), os.Stdout, os.Stderr))
	case "import":
		os.Exit(cmdImport(os.Args[2:], os.Stdout, os.Stderr, os.Stdin))
	case "record":
		os.Exit(cmdRecord(os.Args[2:], os.Stdout, os.Stderr))
	case "serve":
		os.Exit(cmdServe(os.Args[2:], os.Stdout, os.Stderr))
	case "check":
		os.Exit(cmdCheck(os.Args[2:], os.Stdout, os.Stderr))
	case "worker":
		os.Exit(cmdWorker(os.Args[2:], os.Stdout, os.Stderr))
	default:
		msg := fmt.Sprintf("classload: unknown command %q", os.Args[1])
		if m := didYouMean(os.Args[1]); m != "" {
			msg += fmt.Sprintf(" (did you mean %q?)", m)
		}
		fmt.Fprintf(os.Stderr, "%s\n\n%s", msg, usage)
		os.Exit(exitUsage)
	}
}

var commands = []string{"run", "plan", "mock", "check", "serve", "import", "record", "gate", "runs", "compare", "worker", "version", "help"}

// didYouMean returns the closest command within edit distance 2, or "".
func didYouMean(in string) string {
	best, bestD := "", 3
	for _, c := range commands {
		if d := editDistance(in, c); d < bestD {
			best, bestD = c, d
		}
	}
	return best
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			c := 1
			if a[i-1] == b[j-1] {
				c = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+c)
		}
		prev = cur
	}
	return prev[len(b)]
}
