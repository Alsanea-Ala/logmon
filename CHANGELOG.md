# Changelog

All notable changes to this project are recorded here. Versions follow
[Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/); the
rules that map commits to versions are in [CONTRIBUTING.md](CONTRIBUTING.md).

<!--
Release sections below this line are inserted by git-cliff from cliff.toml on
every release. Edit the header above by hand; edit nothing below the marker.
-->

<!-- git-cliff: end of header -->
## [0.2.2] - 2026-11-30

### Bug Fixes

- *(ci)* Refuse release runs from pull requests and forks
- *(ci)* Pin every workflow action to a commit SHA
- *(agent)* Replace invalid UTF-8 before splitting a line into frames
- *(agent)* Read whole journald messages and keep journalctl stderr out of the parser
- *(agent)* Report the error before every retry
- *(agent)* Stop resending a stopped container's last line
- *(server)* Report storage write failures
- *(tui)* Blank C1 control characters in log text
- *(tui)* Keep a rescan that is in flight when records arrive
- *(tui)* Keep collapsed tree folders collapsed
- *(tui)* Open a log file from its tail and skip lines that do not parse
- *(protocol)* Reject names made only of dots
- *(tui)* Keep the log panel live past the 1,000-record cap
- *(agent)* Print the banner once, before collecting
- *(server)* Close every connection on shutdown, handshake included
- *(server)* Keep quiet agents connected
- *(server)* Reject control characters in category and hostname

### Performance

- *(tui)* Skip the file scan for records on known files
- *(server)* Stop ingest from waiting on the TUI render

### Refactor

- *(agent)* Print the startup banner from one function

## [0.2.1] - 2026-10-15

### Bug Fixes

- *(docs)* Three keybinding rows in the README understated what the keys do

## [0.2.0] - 2026-10-15

### Features

- *(server)* Titled panels, a palette, and a working help overlay
- *(server)* Split the sidebar into separate agents and files panels
- *(server)* Colour log lines by severity
- *(tui)* Ingest graph
- *(tui)* A text filter that filters, and line wrapping
- *(tui)* Last-seen and record count on the agents panel
- *(tui)* One key per meaning, and numbered panels
- *(tui)* A log time window on `t`
- *(tui)* A GUI config file
- *(tui)* Size the panels by content and give the focused one two thirds
- *(server)* Carry the source's stated severity on the wire
- *(tui)* Click and wheel, off by default

### Bug Fixes

- *(tui)* The selection row was illegible on a themed terminal
- *(ci)* Install the pre-commit hook and pin the lint toolchain
- *(release)* Nfpm filename template is file_name_template in v2
- *(release)* Extra_files never matched a raw binary
- *(ci)* Anchor the release range on the last tag, not the last bump commit

## [0.1.1] - 2026-10-15

### Bug Fixes

- *(ci)* Make release tag step idempotent on reruns
- *(ci)* Push releases with a personal token

## [0.1.0] - 2026-10-03

### Features

- *(agent)* Add yaml conf
- *(agent)* Cobra CLI, config rewrite and animated banner
- *(protocol)* Bounded NDJSON wire and stored record types
- *(server)* Ingest, headless mode and lazygit-style TUI
- *(tui)* Responsive breakpoint layout and header hardening
- *(agent)* Require an explicit hostname

### Bug Fixes

- *(tui)* Render header on first frame and tighten layout
- *(tui)* Size frames to the terminal and drop chrome backgrounds
- *(ci)* Trigger on main, the default branch
- *(ci)* Install golangci-lint in the pipeline
- *(tui)* Remove a dead width default and empty focus branches
- Correct the git-cliff filter name and the action inputs
- Use git-cliff's shipped template and prepend instead of output

