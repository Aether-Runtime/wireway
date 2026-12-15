package cli

import (
	"slices"
	"testing"
)

func TestCommandBoundary(t *testing.T) {
	command := []string{"echo", "--json", "a b", "--pr", "13", "--"}
	args := append([]string{"on", "github.check.failed", "--dir", ".", "--match=pr=5", "--"}, command...)
	opts, err := parse(args)
	if err != nil {
		t.Fatal(err)
	}
	req, err := opts.request("on", opts.words[1:])
	if err != nil {
		t.Fatal(err)
	}
	if opts.json || req.Sub.Match["pr"] != int64(5) || !slices.Equal(req.Sub.Args, command) {
		t.Fatalf("changed command: %#v", req.Sub)
	}
}

func TestNoCommandWithoutArguments(t *testing.T) {
	for _, name := range []string{"on", "run"} {
		opt, err := parse([]string{name, "--dir", ".", "--"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = opt.request(name, nil); err == nil {
			t.Fatalf("%s accepted an empty command", name)
		}
	}
}

func TestHelpWithoutValue(t *testing.T) {
	opts, err := parse([]string{"--help"})
	if err != nil || !slices.Equal(opts.words, []string{"--help"}) {
		t.Fatalf("parse --help: %#v, %v", opts, err)
	}
	if code := Main([]string{"run", "--help"}); code != 0 {
		t.Fatalf("wireway run --help exited %d, want 0", code)
	}
	if code := Main([]string{"frobnicate"}); code != 64 {
		t.Fatalf("wireway frobnicate exited %d, want 64", code)
	}
}
