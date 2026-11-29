// Command deploy is the home server's deployer.
//
//	deploy [run]                       poll and deploy (see the README)
//	deploy lint --project-dir <dir>    check `docker compose config --format json` on stdin
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/BatMichoo/homeserver/deploy/internal/backup"
	"github.com/BatMichoo/homeserver/deploy/internal/ci"
	"github.com/BatMichoo/homeserver/deploy/internal/compose"
	"github.com/BatMichoo/homeserver/deploy/internal/config"
	"github.com/BatMichoo/homeserver/deploy/internal/deployer"
	"github.com/BatMichoo/homeserver/deploy/internal/git"
	"github.com/BatMichoo/homeserver/deploy/internal/live"
	"github.com/BatMichoo/homeserver/deploy/internal/run"
	"github.com/BatMichoo/homeserver/deploy/internal/tlsinfo"
)

func main() {
	args := os.Args[1:]
	switch {
	case len(args) > 0 && args[0] == "lint":
		os.Exit(lint(args[1:], os.Stdin, os.Stdout))
	case len(args) == 0 || args[0] == "run":
		os.Exit(runDeployer())
	}
	fmt.Fprintln(os.Stderr, "usage: deploy [run] | deploy lint --project-dir <dir>")
	os.Exit(2)
}

// runDeployer polls until stopped (or once, with DEPLOY_ONCE=1).
func runDeployer() int {
	logger := log.New(os.Stdout, "deploy: ", log.LstdFlags)
	dir, err := os.Getwd()
	if err != nil {
		logger.Print(err)
		return 1
	}
	cfg, err := config.Load(os.Getenv, dir)
	if err != nil {
		logger.Print(err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	r := run.Exec{}
	// The checkout belongs to the host user; git refuses it otherwise.
	_, _ = r.Run(ctx, dir, nil, "git", "config", "--global", "--add", "safe.directory", dir)
	if err := os.MkdirAll(filepath.Join(cfg.StateDir, "public"), 0o755); err != nil {
		logger.Print(err)
		return 1
	}

	c := compose.Client{R: r, Dir: dir, OverrideFile: filepath.Join(cfg.StateDir, "override.yaml")}
	d, err := deployer.New(deployer.Deps{
		Cfg:     cfg,
		Git:     git.Git{R: r, Dir: dir},
		Compose: c,
		CI:      ci.Client{Token: cfg.GitHubToken, Log: logger},
		Backup: func(ctx context.Context, p compose.Project, commit string) error {
			files, err := backup.Run(ctx, c, p, filepath.Join(dir, "backups"), commit, cfg.BackupKeep, time.Now())
			for _, f := range files {
				logger.Printf("backed up to %s", f)
			}
			return err
		},
		Expiry: tlsinfo.Expiry,
		Now:    time.Now,
		Log:    logger,
	})
	if err != nil {
		logger.Print(err)
		return 1
	}
	go writeLive(ctx, cfg.StateDir, c, logger)
	logger.Printf("watching %s@%s every %s, on the clock", cfg.Repo, cfg.Branch, cfg.Interval)
	// A fresh status.json first: an update a crashed run left on it isn't
	// running any more.
	if err := d.Touch(); err != nil {
		logger.Printf("status: %v", err)
	}
	if err := d.Resume(ctx); err != nil {
		logger.Printf("resume: %v", err)
	}
	for {
		perr := d.Poll(ctx)
		if perr != nil {
			logger.Printf("poll: %v", perr)
		}
		if err := d.Schedule(ctx); err != nil {
			logger.Printf("schedule: %v", err)
		}
		if err := d.Touch(); err != nil {
			logger.Printf("status: %v", err)
		}
		if cfg.Once {
			if perr != nil {
				return 1
			}
			return 0
		}
		// On the clock (every 30 minutes: at :00 and :30), whenever it started.
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(time.Until(deployer.NextCheck(time.Now(), cfg.Interval))):
		}
	}
}

// writeLive writes public/live.json now and every minute, for the
// dashboard: memory, CPU load, free disk space and the containers. It
// reads only the system and Docker, never the deploy state, so it runs
// beside the deploy loop.
func writeLive(ctx context.Context, stateDir string, c compose.Client, logger *log.Logger) {
	var project string // the compose project's name, once known
	src := live.Sources{
		Proc: "/proc",
		// The checkout's drive, and the media folder's (mounted read-only).
		Disks:  []live.Disk{{Name: "system", Path: c.Dir}, {Name: "media", Path: "/disks/media"}},
		Docker: c.R,
		Project: func(ctx context.Context) (string, error) {
			if project != "" {
				return project, nil
			}
			p, err := c.Config(ctx)
			if err != nil {
				return "", err
			}
			project = p.Name
			return project, nil
		},
	}
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		if err := live.Write(stateDir, live.Collect(cctx, src, time.Now())); err != nil {
			logger.Printf("live: %v", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// lint reports compose services the deployer can't handle well.
func lint(args []string, in io.Reader, out io.Writer) int {
	fs := flag.NewFlagSet("lint", flag.ContinueOnError)
	dir := fs.String("project-dir", ".", "compose project directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	data, err := io.ReadAll(in)
	if err != nil {
		fmt.Fprintln(out, err)
		return 2
	}
	p, err := compose.Parse(data, *dir)
	if err != nil {
		fmt.Fprintln(out, err)
		return 2
	}
	problems := compose.Lint(p, func(source string) bool {
		if !filepath.IsAbs(source) {
			source = filepath.Join(*dir, source)
		}
		fi, err := os.Stat(source)
		return err == nil && fi.Mode().IsRegular()
	})
	for _, pr := range problems {
		fmt.Fprintln(out, pr)
	}
	if len(problems) > 0 {
		return 1
	}
	return 0
}
