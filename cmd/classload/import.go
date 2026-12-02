package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/lumiocraft/classload/internal/importer"
)

// cmdImport turns a HAR, curl commands, an OpenAPI file or a Postman
// collection into a test file. It sends nothing.
func cmdImport(args []string, stdout, stderr io.Writer, stdin io.Reader) int {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: classload import <har|curl|openapi|postman> <input|-> [flags]\n\n"+
			"Writes a test file to stdout (or --out). Nothing is sent. Credentials become {{NAME}}\n"+
			"placeholders to set in the environment. A remote origin is not written as target.base_url\n"+
			"unless you pass --base-url. Read the notes at the top of the output.\n\n")
		fs.PrintDefaults()
	}
	baseURL := fs.String("base-url", "", "target.base_url to use (a remote one still needs ownership confirmation at run time)")
	name := fs.String("name", "", "test name")
	out := fs.String("out", "", "write the test here instead of stdout")
	force := fs.Bool("force", false, "overwrite --out if it exists")
	correlate := fs.Bool("correlate", false, "har: apply correlation (extract a value and reuse it) instead of only suggesting it")
	static := fs.Bool("include-static", false, "har: keep images, css, fonts and scripts")
	noThink := fs.Bool("no-think", false, "har: ignore the recorded gaps between requests")
	maxThink := fs.Duration("max-think", 0, "har: cap one think time (default 10s)")
	envFile := fs.String("env", "", "postman: environment file to read variables from")
	var tags, skip listFlag
	fs.Var(&tags, "tag", "openapi: only operations with this tag, repeatable")
	fs.Var(&skip, "skip-folder", "postman: skip a folder by name, repeatable")
	format, rest := "", args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		format, rest = args[0], args[1:]
	}
	// flags and the input may come in any order; "-" means stdin
	var pos []string
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			if err == flag.ErrHelp {
				return exitOK
			}
			return exitUsage
		}
		rest = nil
		if fs.NArg() > 0 {
			pos = append(pos, fs.Arg(0))
			rest = fs.Args()[1:]
		}
	}
	if len(pos) > 1 {
		fmt.Fprintf(stderr, "classload import: unexpected extra argument %q\n", pos[1])
		return exitUsage
	}
	file := ""
	if len(pos) == 1 {
		file = pos[0]
	}
	if format == "" || file == "" {
		fs.Usage()
		return exitUsage
	}
	var in io.Reader = stdin
	if file != "-" {
		f, err := os.Open(file)
		if err != nil {
			fmt.Fprintln(stderr, "classload import:", err)
			return exitUsage
		}
		defer f.Close()
		in = f
	}
	opt := importer.Options{Name: *name, Correlate: *correlate, IncludeStatic: *static, NoThink: *noThink,
		MaxThink: *maxThink, Tags: tags, SkipGroups: skip}
	if *envFile != "" {
		b, err := os.ReadFile(*envFile)
		if err != nil {
			fmt.Fprintln(stderr, "classload import:", err)
			return exitUsage
		}
		opt.PostmanEnv = b
	}
	res, err := importer.Convert(format, in, *baseURL, opt)
	if err != nil {
		var ex *importer.ExcludedError
		fmt.Fprintln(stderr, "classload import:", err)
		if errors.As(err, &ex) {
			return exitRefused
		}
		return exitUsage
	}
	y, err := res.YAML()
	if err != nil {
		fmt.Fprintln(stderr, "classload import:", err)
		return exitInternal
	}
	if *out == "" {
		stdout.Write(y)
	} else {
		flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
		if *force {
			flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
		}
		f, err := os.OpenFile(*out, flags, 0o644)
		if err != nil {
			fmt.Fprintln(stderr, "classload import:", err, "(use --force to overwrite)")
			return exitUsage
		}
		_, werr := f.Write(y)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			fmt.Fprintln(stderr, "classload import:", werr)
			return exitInternal
		}
		fmt.Fprintf(stderr, "wrote %s (%d step(s))\n", *out, len(res.Test.Scenarios[0].Steps))
	}
	for _, w := range res.Warnings {
		fmt.Fprintln(stderr, "note:", w)
	}
	if len(res.Env) > 0 {
		fmt.Fprintln(stderr, "note: set these environment variables before running:", strings.Join(res.Env, ", "))
	}
	return exitOK
}

// cmdRecord runs the loopback recording proxy until interrupted, then writes a HAR.
func cmdRecord(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("record", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: classload record --target <origin> --out <file.har> [flags]\n\n"+
			"Starts a reverse proxy on a loopback address that forwards to one origin you own and\n"+
			"records the traffic as a HAR. Point your browser or client at the proxy, press Ctrl-C to stop.\n"+
			"Authorization and cookie values are redacted in the file.\n\n")
		fs.PrintDefaults()
	}
	target := fs.String("target", "", "origin to forward to, such as http://localhost:3000")
	listen := fs.String("listen", "127.0.0.1:8899", "loopback address to listen on")
	out := fs.String("out", "", "HAR file to write")
	yes := fs.String("yes", "", "confirm a non-local target by repeating its host:port")
	force := fs.Bool("force", false, "overwrite --out if it exists")
	dur := fs.Duration("duration", 0, "stop by itself after this long (default: until Ctrl-C)")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return exitOK
		}
		return exitUsage
	}
	if *target == "" || *out == "" {
		fs.Usage()
		return exitUsage
	}
	if !*force {
		if _, err := os.Stat(*out); err == nil {
			fmt.Fprintf(stderr, "classload record: %s exists (use --force to overwrite)\n", *out)
			return exitUsage
		}
	}
	rec, err := importer.NewRecorder(importer.RecordOptions{Listen: *listen, Target: *target, ConfirmHost: *yes})
	if err != nil {
		var ex *importer.ExcludedError
		fmt.Fprintln(stderr, "classload record:", err)
		if errors.As(err, &ex) || strings.Contains(err.Error(), "loopback") || strings.Contains(err.Error(), "not local") {
			return exitRefused
		}
		return exitUsage
	}
	if err := rec.Start(); err != nil {
		fmt.Fprintln(stderr, "classload record:", err)
		return exitInternal
	}
	fmt.Fprintf(stdout, "recording http://%s -> %s. Press Ctrl-C to stop and write %s\n", rec.Addr(), *target, *out)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if *dur > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *dur)
		defer cancel()
	}
	<-ctx.Done()
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	har, err := rec.Stop(sctx)
	if err != nil {
		fmt.Fprintln(stderr, "classload record:", err)
		return exitInternal
	}
	if err := os.WriteFile(*out, har, 0o600); err != nil {
		fmt.Fprintln(stderr, "classload record:", err)
		return exitInternal
	}
	fmt.Fprintf(stdout, "wrote %s (contains request and response bodies: treat it as sensitive)\n", *out)
	return exitOK
}
