// Copyright 2026 Valentyn Shybanov
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// SPDX-License-Identifier: Apache-2.0

// Command resource-leased is both the lease daemon and its CLI client.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/olostan/resource-leased/internal/client"
	"github.com/olostan/resource-leased/internal/config"
	"github.com/olostan/resource-leased/internal/install"
	"github.com/olostan/resource-leased/internal/lease"
	"github.com/olostan/resource-leased/internal/proc"
	"github.com/olostan/resource-leased/internal/server"
	"github.com/olostan/resource-leased/internal/telemetry"
	"github.com/olostan/resource-leased/internal/version"
)

const (
	exitOK    = 0
	exitError = 1
	exitBusy  = 75 // EX_TEMPFAIL
)

type app struct {
	stdout, stderr io.Writer
	ppid           int
}

func main() {
	a := app{stdout: os.Stdout, stderr: os.Stderr, ppid: proc.New().ShellOwner(os.Getppid())}
	os.Exit(a.run(os.Args[1:]))
}

type options struct {
	resource, config, socket, owner, token, use, priority string
	ttl, wait, since                                      time.Duration
	pid                                                   int
	json                                                  bool
}

func needsResource(cmd string) bool {
	return cmd == "acquire" || cmd == "release" || cmd == "renew"
}

// flags defines the flags of a command.
func flags(cmd string, o *options) *flag.FlagSet {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard) // errors and help are printed by run
	fs.StringVar(&o.config, "config", config.Path(), "config file")
	fs.StringVar(&o.socket, "socket", os.Getenv("RLEASE_SOCKET"), "daemon socket")
	if needsResource(cmd) {
		fs.IntVar(&o.pid, "pid", 0, "owner process (default: parent process)")
	}
	switch cmd {
	case "stats":
		fs.DurationVar(&o.since, "since", 24*time.Hour, "how far back to summarize")
	case "acquire":
		fs.DurationVar(&o.ttl, "ttl", 0, "expected duration (advisory)")
		fs.DurationVar(&o.wait, "wait", 0, "how long to wait if busy")
		fs.StringVar(&o.owner, "owner", "", "label shown to others")
		fs.StringVar(&o.priority, "priority", "", "place in the queue: low, normal or high")
		fs.StringVar(&o.use, "use", "", "what it is for, e.g. a model; shared resources admit equal values together")
	case "renew":
		fs.DurationVar(&o.ttl, "ttl", 0, "expected duration from now")
		fs.StringVar(&o.token, "token", "", "lease id")
	case "release":
		fs.StringVar(&o.token, "token", "", "lease id")
	}
	if needsResource(cmd) || cmd == "resources" || cmd == "status" || cmd == "stats" {
		fs.BoolVar(&o.json, "json", false, "JSON output")
	}
	return fs
}

// parse accepts flags before and after the resource name.
func (a app) parse(cmd string, args []string) (options, error) {
	var o options
	fs := flags(cmd, &o)
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return o, err
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
	want := 0
	if needsResource(cmd) {
		want = 1
	}
	if len(positional) != want {
		return o, fmt.Errorf("%s: expected %d argument(s), got %q", cmd, want, positional)
	}
	if needsResource(cmd) {
		o.resource = positional[0]
		set := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
		// An empty token or a zero pid usually means an unset shell variable.
		// Falling back to the parent's pid could release the wrong lease.
		if (set["token"] && o.token == "") || (set["pid"] && o.pid <= 0) {
			return o, errors.New("--token and --pid must not be empty")
		}
		if o.token == "" && o.pid == 0 {
			if a.ppid <= 1 {
				return o, errors.New("parent process is init; pass --pid")
			}
			o.pid = a.ppid
		}
	}
	return o, nil
}

func (a app) run(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.stderr, usage)
		return exitError
	}
	cmd := args[0]
	switch cmd {
	case "help", "-h", "--help":
		text := usage
		if len(args) > 1 {
			if t, ok := commandHelp[args[1]]; ok {
				text = t
			}
		}
		fmt.Fprint(a.stdout, text)
		return exitOK
	case "acquire", "release", "renew", "resources", "status", "events", "stats", "reload", "version", "daemon", "install", "uninstall":
	default:
		fmt.Fprintf(a.stderr, "unknown command %q\n%s", cmd, usage)
		return exitError
	}
	o, err := a.parse(cmd, args[1:])
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(a.stdout, commandHelp[cmd])
		return exitOK
	}
	if err != nil {
		err = fmt.Errorf("%w (see: rlease %s --help)", err, cmd)
	}
	code := exitError
	if err == nil {
		code, err = a.command(cmd, o)
	}
	if err != nil {
		fmt.Fprintln(a.stderr, "rlease:", err)
	}
	return code
}

func (a app) command(cmd string, o options) (int, error) {
	cfg, err := config.Load(o.config)
	if err != nil {
		// uninstall must work even with a broken config.
		if cmd != "uninstall" {
			return exitError, err
		}
		cfg, _ = config.Parse([]byte(config.Default))
	}
	if o.socket != "" {
		cfg.Socket = o.socket
	} else {
		cfg.Socket = fallbackSocket(cfg.Socket)
	}
	c := client.New(cfg.Socket)

	switch cmd {
	case "daemon":
		return a.daemon(cfg, o)
	case "install", "uninstall":
		return a.install(cmd, o.config, c)
	case "resources":
		return a.resources(c, o)
	case "status":
		return a.status(c, o)
	case "stats":
		return a.stats(c, o)
	case "reload":
		return a.reload(c)
	case "version":
		return a.version(c)
	case "events":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := c.Events(ctx, func(e string) { fmt.Fprintln(a.stdout, e) }); err != nil {
			return exitError, err
		}
		return exitOK, nil
	}

	var path string
	var body any
	ttl, wait := "", ""
	if o.ttl != 0 {
		ttl = o.ttl.String()
	}
	if o.wait != 0 {
		wait = o.wait.String()
	}
	switch cmd {
	case "acquire":
		if o.owner == "" {
			o.owner = defaultOwner()
		}
		path, body = "/v1/acquire", server.AcquireRequest{Resource: o.resource, Use: o.use, TTL: ttl, Wait: wait, Owner: o.owner, PID: o.pid, Priority: o.priority, Progress: o.wait > 0}
	case "release":
		path, body = "/v1/release", server.ReleaseRequest{Resource: o.resource, Token: o.token, PID: o.pid}
	case "renew":
		path, body = "/v1/renew", server.RenewRequest{Resource: o.resource, TTL: ttl, Token: o.token, PID: o.pid}
	}
	resp, err := c.PostProgress(context.Background(), path, body, func(q server.Response) {
		behind := ""
		if l := q.Lease; l != nil {
			behind = fmt.Sprintf(", waiting for %q on %s, %s", l.Owner, l.Resource, eta(l.RemainingSeconds))
		}
		fmt.Fprintf(a.stderr, "queued for %s: position %d%s\n", o.resource, q.Position, behind)
	})
	if err != nil {
		return exitError, err
	}
	return a.report(cmd, o, resp)
}

func (a app) report(cmd string, o options, r server.Response) (int, error) {
	code := exitOK
	switch r.Error {
	case "":
	case "busy":
		code = exitBusy
	default:
		code = exitError
	}
	if o.json {
		return code, json.NewEncoder(a.stdout).Encode(r)
	}
	switch {
	case r.Error == "busy":
		l := r.Lease
		held := l.Resource
		if l.Use != "" {
			held += " use=" + l.Use
		}
		hint := "do not use it; to queue for it, add --wait 5m"
		if o.wait > 0 {
			hint = "do not use it; gave up after " + o.wait.String() + ", try later or wait longer"
		}
		return code, fmt.Errorf("%s is busy: held=%s owner=%q pid=%d lease=%s holders=%d started=%s expires=%s, %s\n%s",
			o.resource, held, l.Owner, l.PID, l.ID, r.Holders, l.StartedAt.Format(time.RFC3339), l.ExpiresAt.Format(time.RFC3339), eta(l.RemainingSeconds), hint)
	case r.Error != "":
		return code, errors.New(r.Message)
	case cmd == "acquire":
		// Only the token goes to stdout: token=$(rlease acquire gpu0)
		fmt.Fprintln(a.stdout, r.Lease.ID)
		fmt.Fprintf(a.stderr, "acquired %s for pid %d, %s\n", r.Lease.Resource, r.Lease.PID, eta(r.Lease.RemainingSeconds))
		keys := make([]string, 0, len(r.Env))
		for k := range r.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(a.stderr, "env hint: %s=%s\n", k, r.Env[k])
		}
	case cmd == "release":
		if r.Released != nil && *r.Released {
			fmt.Fprintf(a.stdout, "released %s\n", o.resource)
		} else {
			fmt.Fprintf(a.stdout, "nothing to release: you do not hold %s\n", o.resource)
		}
	case cmd == "renew":
		fmt.Fprintf(a.stdout, "renewed %s, %s\n", r.Lease.Resource, eta(r.Lease.RemainingSeconds))
	}
	return code, nil
}

func (a app) status(c *client.Client, o options) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, err := c.Status(ctx)
	if err != nil {
		return exitError, err
	}
	if o.json {
		return exitOK, json.NewEncoder(a.stdout).Encode(st)
	}
	w := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "RESOURCE\tSTATE\tHELD AS\tOWNER\tPID\tLEASE\tWAITING\tETA\tDESCRIPTION")
	for _, r := range st.Resources {
		state, as, owner, pid, id, when := "free", "-", "-", "-", "-", "-"
		if l := r.Lease; l != nil {
			state, as, owner, id, when = "busy", l.Resource, strconv.Quote(l.Owner), l.ID, eta(l.RemainingSeconds)
			if l.Use != "" {
				as += ":" + l.Use
			}
			if n := len(r.Leases); n > 1 {
				owner += fmt.Sprintf(" +%d", n-1)
			}
			if l.PID > 0 {
				pid = strconv.Itoa(l.PID)
			}
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\n", r.Name, state, as, owner, pid, id, r.Waiters, when, r.Description)
	}
	if err := w.Flush(); err != nil || len(st.Queue) == 0 {
		return exitOK, err
	}
	fmt.Fprintln(a.stdout)
	fmt.Fprintln(w, "QUEUE\tWANTS\tPRIORITY\tOWNER\tPID\tWAITING FOR")
	for _, q := range st.Queue {
		wants, pid := q.Resource, "-"
		if q.Use != "" {
			wants += ":" + q.Use
		}
		if q.PID > 0 {
			pid = strconv.Itoa(q.PID)
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%q\t%s\t%s\n", q.Position, wants, q.Priority, q.Owner, pid, human(time.Duration(q.WaitingSeconds)*time.Second))
	}
	return exitOK, w.Flush()
}

// resourceInfo is the unchanging part of a resource's status.
type resourceInfo struct {
	Name        string            `json:"name"`
	Aliases     []string          `json:"aliases,omitempty"`
	Description string            `json:"description,omitempty"`
	Endpoint    string            `json:"endpoint,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	Requires    []string          `json:"requires,omitempty"`
	Shared      bool              `json:"shared,omitempty"`
}

// resources lists what the running daemon offers.
func (a app) resources(c *client.Client, o options) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, err := c.Status(ctx)
	if err != nil {
		return exitError, err
	}
	list := make([]resourceInfo, 0, len(st.Resources))
	for _, r := range st.Resources {
		list = append(list, resourceInfo{Name: r.Name, Aliases: r.Aliases, Description: r.Description,
			Endpoint: r.Endpoint, Labels: r.Labels, Env: r.Env, Requires: r.Requires, Shared: r.Shared})
	}
	if o.json {
		return exitOK, json.NewEncoder(a.stdout).Encode(map[string]any{"resources": list})
	}
	orDash := func(s string) string {
		if s == "" {
			return "-"
		}
		return s
	}
	w := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tALIASES\tENDPOINT\tUSES\tDESCRIPTION")
	for _, r := range list {
		uses := strings.Join(r.Requires, "+")
		switch {
		case r.Shared && uses != "":
			uses += ", shared"
		case r.Shared:
			uses = "shared"
		case uses == "":
			uses = "exclusive"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.Name, orDash(strings.Join(r.Aliases, ", ")), orDash(r.Endpoint), uses, r.Description)
	}
	return exitOK, w.Flush()
}

func (a app) stats(c *client.Client, o options) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var st telemetry.Stats
	if err := c.Get(ctx, "/v1/stats?since="+o.since.String(), &st); err != nil {
		return exitError, err
	}
	if o.json {
		return exitOK, json.NewEncoder(a.stdout).Encode(st)
	}
	if !st.Enabled {
		fmt.Fprintln(a.stdout, "usage history is disabled (history_file is empty)")
		return exitOK, nil
	}
	secs := func(s float64) string { return human(time.Duration(s * float64(time.Second))) }
	w := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "RESOURCE\tUSE\tOWNER\tLEASES\tHELD\tAVG WAIT\tMAX WAIT\tOVERRUN\tRECLAIMED\tREJECTED\tGAVE UP")
	for _, r := range st.Rows {
		avg := 0.0
		if r.Leases > 0 {
			avg = r.WaitSeconds / float64(r.Leases)
		}
		use := r.Use
		if use == "" {
			use = "-"
		}
		fmt.Fprintf(w, "%s\t%s\t%q\t%d\t%s\t%s\t%s\t%d\t%d\t%d\t%d\n",
			r.Resource, use, r.Owner, r.Leases, secs(r.HeldSeconds), secs(avg), secs(r.MaxWaitSeconds),
			r.Overruns, r.Reclaimed, r.Rejected, r.Abandoned)
	}
	return exitOK, w.Flush()
}

func (a app) reload(c *client.Client) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r, err := c.Reload(ctx)
	if err != nil {
		return exitError, err
	}
	if !r.Reloaded {
		return exitError, errors.New(r.Message)
	}
	fmt.Fprintln(a.stdout, "reloaded")
	if len(r.RestartNeeded) > 0 {
		fmt.Fprintf(a.stderr, "not applied until a restart: %s\n", strings.Join(r.RestartNeeded, ", "))
	}
	return exitOK, nil
}

func (a app) version(c *client.Client) (int, error) {
	fmt.Fprintf(a.stdout, "client %s\n", version.String())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, err := c.Status(ctx)
	if err != nil {
		return exitError, err
	}
	if st.Version == "" {
		st.Version = "unknown (older than this command)"
	}
	fmt.Fprintf(a.stdout, "daemon %s\n", st.Version)
	return exitOK, nil
}

func (a app) daemon(cfg *config.Config, o options) (int, error) {
	log.SetFlags(0) // journald adds timestamps
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// cfg.Socket may carry a --socket override; compare reloads with the file.
	started, err := config.Load(o.config)
	if err != nil {
		return exitError, err
	}
	m := lease.NewManager(cfg, proc.New())
	t := telemetry.New(cfg.History)
	m.Observe = t.Record
	r := &server.Reloader{Path: o.config, Started: *started, Manager: m, Collector: t}

	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	go func() {
		for range hup {
			if _, err := r.Reload(); err != nil {
				log.Printf("reload failed, keeping the old configuration: %v", err)
			}
		}
	}()

	log.Printf("resource-leased %s", version.String())
	if err := server.Serve(ctx, cfg, r); err != nil {
		return exitError, err
	}
	return exitOK, nil
}

func (a app) install(cmd, cfgPath string, c *client.Client) (int, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return exitError, err
	}
	exe, err := os.Executable()
	if err != nil {
		return exitError, err
	}
	if cfgPath, err = filepath.Abs(cfgPath); err != nil {
		return exitError, err
	}
	i := &install.Installer{
		Home: home, UnitDir: install.UnitDir(home), ConfigPath: cfgPath, Source: exe,
		Out: a.stdout, Systemctl: install.Systemctl,
		ActiveLeases: func() int {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			st, _ := c.Status(ctx)
			ids := map[string]bool{}
			for _, r := range st.Resources {
				for _, l := range r.Leases {
					ids[l.ID] = true
				}
				if r.Lease != nil { // daemons before shared leases
					ids[r.Lease.ID] = true
				}
			}
			return len(ids)
		},
	}
	if cmd == "install" {
		err = i.Install()
	} else {
		err = i.Uninstall()
	}
	if err != nil {
		return exitError, err
	}
	return exitOK, nil
}

// fallbackSocket finds the daemon from environments without XDG_RUNTIME_DIR
// (cron, some agent sandboxes).
func fallbackSocket(path string) string {
	if os.Getenv("XDG_RUNTIME_DIR") != "" || path != config.DefaultSocket() {
		return path
	}
	p := fmt.Sprintf("/run/user/%d/resource-leased.sock", os.Getuid())
	if _, err := os.Lstat(p); err == nil {
		return p
	}
	return path
}

func defaultOwner() string {
	user := os.Getenv("USER")
	dir, err := os.Getwd()
	if err != nil {
		return user
	}
	return user + ":" + filepath.Base(dir)
}

// eta renders the advisory remaining time.
func eta(seconds int64) string {
	d := time.Duration(seconds) * time.Second
	if d < 0 {
		return "overdue by " + human(-d)
	}
	return "est. release in: ~" + human(d)
}

func human(d time.Duration) string {
	h, m, s := int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh %dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm %ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}
