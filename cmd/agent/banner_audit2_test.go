package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/Alsanea-Ala/logmon/internal/agent"
)

// TestBannerIsFullyPrintedBeforeRunStarts guards finding 6: the agent used to
// start the banner in a goroutine and only wait for it after run returned, so
// run's own stderr output could be written while the banner was still being
// (re)drawn. This checks that by the time run is invoked, the banner's
// complete output is already on stdout and nothing from the banner can land
// afterward.
func TestBannerIsFullyPrintedBeforeRunStarts(t *testing.T) {
	t.Setenv("LOGMON_AGENT_TOKEN", "01234567890123456789012345678901")

	src, err := agent.ParseSource("file", "/var/log/app.log,app1,cat1,false")
	if err != nil {
		t.Fatal(err)
	}
	wantCfg := agent.DefaultConfig()
	wantCfg.Token = "01234567890123456789012345678901"
	wantCfg.ID = "agent-1"
	wantCfg.Hostname = "host1"
	wantCfg.Server = "127.0.0.1:9000"
	wantCfg.Sources = []agent.Source{src}

	var banner bytes.Buffer
	printBanner(&banner, wantCfg, nil, "", false)
	wantBanner := banner.String()

	const sentinel = "RUN STARTED\n"
	runCalled := false
	cmd := newCommand(func(_ context.Context, _ agent.Config) error {
		runCalled = true
		fmt.Fprint(os.Stdout, sentinel)
		return nil
	})
	cmd.SetArgs([]string{
		"--id", "agent-1",
		"--hostname", "host1",
		"--server", "127.0.0.1:9000",
		"--file", "/var/log/app.log,app1,cat1,false",
	})

	output := captureStdout(t, func() {
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
	})

	if !runCalled {
		t.Fatal("run was not called")
	}
	want := wantBanner + sentinel
	if output != want {
		t.Fatalf("banner and run output were interleaved or out of order:\ngot:  %q\nwant: %q", output, want)
	}
}
