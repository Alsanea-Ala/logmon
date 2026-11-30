package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Alsanea-Ala/logmon/internal/agent"
	"github.com/Alsanea-Ala/logmon/internal/protocol"
	"github.com/spf13/cobra"
)

type options struct {
	config     string
	id         string
	hostname   string
	server     string
	retry      bool
	retryDelay time.Duration
	files      []string
	journals   []string
	docker     []string
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newCommand(agent.Run).ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func newCommand(run func(context.Context, agent.Config) error) *cobra.Command {
	defaults := agent.DefaultConfig()
	var opts options
	cmd := &cobra.Command{
		Use:          "agent",
		Short:        "Collect Linux logs and send them to a Logmon server",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := agent.LoadConfig(opts.config)
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}
			flags := cmd.Flags()
			if flags.Changed("id") {
				cfg.ID = opts.id
			}
			if flags.Changed("hostname") {
				cfg.Hostname = opts.hostname
			}
			if flags.Changed("server") {
				cfg.Server = opts.server
			}
			if flags.Changed("retry") {
				cfg.Retry = opts.retry
			}
			if flags.Changed("retry-delay") {
				cfg.RetryDelay = opts.retryDelay
			}
			if flags.Changed("file") || flags.Changed("journal") || flags.Changed("docker") {
				cfg.Sources = nil
				groups := []struct {
					kind  string
					specs []string
				}{{"file", opts.files}, {"journald", opts.journals}, {"docker", opts.docker}}
				for _, group := range groups {
					for _, spec := range group.specs {
						source, err := agent.ParseSource(group.kind, spec)
						if err != nil {
							return err
						}
						cfg.Sources = append(cfg.Sources, source)
					}
				}
			}

			validationErr := cfg.Validate()

			// Print the banner fully before run starts, so run's stderr
			// output (e.g. "retrying in ...") is never written underneath
			// a banner that is still being drawn.
			showBanner(cfg, validationErr)

			if validationErr != nil {
				return validationErr
			}

			return run(cmd.Context(), cfg)
		},
	}

	flags := cmd.Flags()
	flags.StringVar(&opts.config, "config", "", "optional YAML config path")
	flags.StringVar(&opts.id, "id", "", "agent ID")
	flags.StringVar(&opts.hostname, "hostname", "", "agent hostname label; required unless set in YAML")
	flags.StringVar(&opts.server, "server", defaults.Server, "server host:port")
	flags.BoolVar(&opts.retry, "retry", defaults.Retry, "retry failed sources and connections")
	flags.DurationVar(&opts.retryDelay, "retry-delay", defaults.RetryDelay, "delay before retry")
	flags.StringArrayVar(&opts.files, "file", nil, "file source: path,app,category,from-beginning")
	flags.StringArrayVar(&opts.journals, "journal", nil, "journald source: unit,app,category,from-beginning")
	flags.StringArrayVar(&opts.docker, "docker", nil, "Docker source: container,app,category,from-beginning")
	return cmd
}

const (
	colorReset = "\x1b[0m"
	colorDark  = "\x1b[38;5;31m" // dark cyan-blue
	colorWhite = "\x1b[37m"
	colorGreen = "\x1b[32m"
	colorRed   = "\x1b[31m"
	colorDim   = "\x1b[2m"
)

// LOGMON banner - user provided design
const logo = `██╗      ██████╗  ██████╗ ███╗   ███╗ ██████╗ ███╗   ██╗
██║     ██╔═══██╗██╔════╝ ████╗ ████║██╔═══██╗████╗  ██║
██║     ██║   ██║██║  ███╗██╔████╔██║██║   ██║██╔██╗ ██║
██║     ██║   ██║██║   ██║██║╚██╔╝██║██║   ██║██║╚██╗██║
███████╗╚██████╔╝╚██████╔╝██║ ╚═╝ ██║╚██████╔╝██║ ╚████║
╚══════╝ ╚═════╝  ╚═════╝ ╚═╝     ╚═╝ ╚═════╝ ╚═╝  ╚═══╝`

// showBanner renders the startup banner once, synchronously, so the caller
// can be sure it is fully written to stdout before anything else is printed.
func showBanner(cfg agent.Config, validationErr error) {
	if !shouldColor() {
		printBanner(os.Stdout, cfg, validationErr, "", false)
		return
	}

	fmt.Fprint(os.Stdout, "\x1b[H\x1b[2J")
	printBanner(os.Stdout, cfg, validationErr, colorDark, true)
}

// printBanner renders the logo, the config summary, and any validation error
// to w. logoColor is ignored unless useColor is set.
func printBanner(w io.Writer, cfg agent.Config, validationErr error, logoColor string, useColor bool) {
	if useColor {
		fmt.Fprint(w, logoColor)
	}
	fmt.Fprint(w, logo)
	if useColor {
		fmt.Fprint(w, colorReset)
	}
	fmt.Fprint(w, "\n\n")

	// separator
	if useColor {
		fmt.Fprint(w, colorDim)
	}
	fmt.Fprint(w, "---info---")
	if useColor {
		fmt.Fprint(w, colorReset)
	}
	fmt.Fprint(w, "\n\n")

	printInfo(w, "id", cfg.ID, validationErr != nil && !protocol.ValidName(cfg.ID), useColor)
	printInfo(w, "hostname", cfg.Hostname, false, useColor)
	printInfo(w, "server", cfg.Server, cfg.Server == "", useColor)
	printInfo(w, "retry", fmt.Sprintf("%v (%v)", cfg.Retry, cfg.RetryDelay), false, useColor)
	tokenStatus := "set"
	tokenBad := false
	if cfg.Token == "" {
		tokenStatus = "missing"
		tokenBad = true
	}
	printInfo(w, "token", tokenStatus, tokenBad, useColor)
	printInfo(w, "sources", fmt.Sprintf("%d", len(cfg.Sources)), len(cfg.Sources) == 0, useColor)

	for i, src := range cfg.Sources {
		var detail string
		bad := false
		switch src.Type {
		case "file":
			detail = fmt.Sprintf("file %s/%s -> %s", src.App, src.Category, src.Path)
			bad = src.Path == ""
		case "journald":
			detail = fmt.Sprintf("journald %s/%s -> %s", src.App, src.Category, src.Unit)
			bad = src.Unit == ""
		case "docker":
			detail = fmt.Sprintf("docker %s/%s -> %s", src.App, src.Category, src.Container)
			bad = src.Container == ""
		default:
			detail = fmt.Sprintf("unknown %s/%s", src.App, src.Category)
			bad = true
		}
		printInfo(w, fmt.Sprintf("  [%d]", i+1), detail, bad, useColor)
	}

	if validationErr != nil {
		prefix := "error"
		if useColor {
			prefix = colorRed + "error" + colorReset
		}
		fmt.Fprintf(w, "%s: %v\n", prefix, validationErr)
	}
}

func printInfo(w io.Writer, label, value string, bad bool, useColor bool) {
	l := label
	v := value
	if useColor {
		l = colorWhite + label + colorReset
		if bad {
			v = colorRed + value + colorReset
		} else {
			v = colorGreen + value + colorReset
		}
	} else if bad {
		v = "[ERROR] " + value
	}
	fmt.Fprintf(w, "%s: %s\n", l, v)
}

func shouldColor() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	fi, _ := os.Stdout.Stat()
	return (fi.Mode() & os.ModeCharDevice) != 0
}
