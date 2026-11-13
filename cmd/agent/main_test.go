package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Alsanea-Ala/logmon/internal/agent"
)

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = w
	fn()
	os.Stdout = orig
	w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func bannerFixtures() (invalidCfg, validCfg agent.Config, invalidErr error) {
	invalidCfg = agent.Config{}
	invalidErr = invalidCfg.Validate()

	validCfg = agent.Config{
		ID:         "agent-1",
		Hostname:   "host1",
		Server:     "127.0.0.1:9000",
		Token:      "01234567890123456789012345678901",
		Retry:      true,
		RetryDelay: 2 * time.Second,
		Sources: []agent.Source{
			{Type: "file", App: "app1", Category: "cat1", Path: "/var/log/app1.log"},
			{Type: "journald", App: "app2", Category: "cat2", Unit: "app2.service"},
			{Type: "docker", App: "app3", Category: "cat3", Container: "app3-container"},
		},
	}
	return invalidCfg, validCfg, invalidErr
}

// These golden strings were captured from printStaticBanner and renderFrame
// before they were merged into printBanner, by running both through
// captureStdout and transcribing the result. They pin the exact bytes that
// must still come out of printBanner for the no-colour/validation-error path
// (used when NO_COLOR or non-TTY) and the colour/valid-config path (used by
// both the ticker and the final static frame on ctx.Done, which always
// render with colorDark/colorIdx 0).
const wantNoColorInvalid = logo + "\n\n" +
	"---info---" + "\n\n" +
	"id: [ERROR] \n" +
	"hostname: \n" +
	"server: [ERROR] \n" +
	"retry: false (0s)\n" +
	"token: [ERROR] missing\n" +
	"sources: [ERROR] 0\n" +
	"error: agent id must contain only letters, numbers, dot, dash, or underscore\n"

const wantColorValid = colorDark + logo + colorReset + "\n\n" +
	colorDim + "---info---" + colorReset + "\n\n" +
	colorWhite + "id" + colorReset + ": " + colorGreen + "agent-1" + colorReset + "\n" +
	colorWhite + "hostname" + colorReset + ": " + colorGreen + "host1" + colorReset + "\n" +
	colorWhite + "server" + colorReset + ": " + colorGreen + "127.0.0.1:9000" + colorReset + "\n" +
	colorWhite + "retry" + colorReset + ": " + colorGreen + "true (2s)" + colorReset + "\n" +
	colorWhite + "token" + colorReset + ": " + colorGreen + "set" + colorReset + "\n" +
	colorWhite + "sources" + colorReset + ": " + colorGreen + "3" + colorReset + "\n" +
	colorWhite + "  [1]" + colorReset + ": " + colorGreen + "file app1/cat1 -> /var/log/app1.log" + colorReset + "\n" +
	colorWhite + "  [2]" + colorReset + ": " + colorGreen + "journald app2/cat2 -> app2.service" + colorReset + "\n" +
	colorWhite + "  [3]" + colorReset + ": " + colorGreen + "docker app3/cat3 -> app3-container" + colorReset + "\n"

func TestPrintBannerMatchesPreRefactorOutput(t *testing.T) {
	invalidCfg, validCfg, invalidErr := bannerFixtures()

	noColorInvalid := captureStdout(t, func() { printBanner(os.Stdout, invalidCfg, invalidErr, "", false) })
	if noColorInvalid != wantNoColorInvalid {
		t.Fatalf("no-colour + validation error changed:\ngot:  %q\nwant: %q", noColorInvalid, wantNoColorInvalid)
	}

	colorValidStatic := captureStdout(t, func() { printBanner(os.Stdout, validCfg, nil, colorDark, true) })
	if colorValidStatic != wantColorValid {
		t.Fatalf("colour + valid config (static path) changed:\ngot:  %q\nwant: %q", colorValidStatic, wantColorValid)
	}

	colorValidFrame := captureStdout(t, func() { printBanner(os.Stdout, validCfg, nil, logoColors[0], true) })
	if colorValidFrame != wantColorValid {
		t.Fatalf("colour + valid config (ticker path) changed:\ngot:  %q\nwant: %q", colorValidFrame, wantColorValid)
	}
}

func TestConfigPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.yaml")
	data := []byte("id: yaml-agent\nhostname: yaml-host\nserver: yaml:9000\ntoken: 01234567890123456789012345678901\nretry: true\nretry_delay: 10s\nsources:\n  - type: file\n    path: app.log\n    app: yaml-app\n    category: yaml\n")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	var got agent.Config
	cmd := newCommand(func(_ context.Context, cfg agent.Config) error {
		got = cfg
		return nil
	})
	cmd.SetArgs([]string{
		"--config", path,
		"--id", "flag-agent",
		"--server", "flag:9000",
		"--retry=false",
		"--retry-delay", "3s",
		"--journal", "billing.service,billing,service,false",
	})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if got.ID != "flag-agent" || got.Server != "flag:9000" || got.Retry || got.RetryDelay != 3*time.Second {
		t.Fatalf("flags did not override YAML: %+v", got)
	}
	if got.Hostname != "yaml-host" {
		t.Fatalf("hostname from YAML was not preserved: %+v", got)
	}
	if len(got.Sources) != 1 || got.Sources[0].Type != "journald" || got.Sources[0].Unit != "billing.service" {
		t.Fatalf("source flags did not replace YAML sources: %+v", got.Sources)
	}
}
