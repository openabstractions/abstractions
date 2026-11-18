// Command question-app is a small unknown app for the Sandbox question
// window lane. It carries an application manifest with several requests as
// its OA_APPLICATION_MANIFEST resource and registers itself with the local
// runtime, which asks the person about it. It prints the runtime's answer
// as one JSON line.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	applications "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "-words" {
		if err := printWords(os.Args[2], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "question-app:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "-notify" {
		if err := notify(); err != nil {
			fmt.Fprintln(os.Stderr, "question-app:", err)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "question-app:", err)
		os.Exit(1)
	}
}

func run() error {
	program, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	binding, err := facade.Discover().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return err
	}
	change, err := applications.NewApplicationsClient(binding.Transport().WithContext(ctx)).Register(applications.RegisterRequest{Program: program})
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]string{
		"outcome": change.Outcome.String(), "revision": change.Revision, "reason": change.Reason})
}
