// Command backup is the home server's nightly backup service.
//
//	backup [run]    back up every night at BACKUP_AT (see the README)
//	backup now      take one backup now
//	backup restore [--verify-only] [--part P] [name]
//	                check a backup and put it back (the newest by default)
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/BatMichoo/homeserver/backup/internal/compose"
	"github.com/BatMichoo/homeserver/backup/internal/lock"
	"github.com/BatMichoo/homeserver/backup/internal/run"
	"github.com/BatMichoo/homeserver/backup/internal/schedule"
	"github.com/BatMichoo/homeserver/backup/internal/snapshot"
	"github.com/BatMichoo/homeserver/backup/internal/status"
)

const (
	backupDir = "/backups"
	publicDir = "/public"
	readyFile = "/tmp/ready" // the healthcheck's
	// stoppedName is the file in the checkout's .deploy listing services a
	// backup stopped and hasn't started again (see snapshot.StartStopped).
	stoppedName = "backup-stopped"
	lockWait    = 30 * time.Minute
	retryWait   = time.Hour // after a failed night
)

func main() {
	args := os.Args[1:]
	switch {
	case len(args) == 0 || args[0] == "run":
		os.Exit(runLoop())
	case args[0] == "now":
		os.Exit(runNow())
	case args[0] == "restore":
		os.Exit(runRestore(args[1:]))
	}
	fmt.Fprintln(os.Stderr, "usage: backup [run] | backup now | backup restore [--verify-only] [--part P] [name]")
	os.Exit(2)
}

// deps is what one backup needs.
type deps struct {
	Compose    snapshot.Compose
	R          run.Runner // git, for the checkout's commit
	ProjectDir string     // the checkout
	BackupDir  string
	PublicDir  string
	Keep       int
	LockWait   time.Duration
	Now        func() time.Time
	Log        *log.Logger
	// Next, when set, says when the next backup runs after this one (ok
	// is whether it succeeded); it goes into the status. Nil for `now`.
	Next func(ok bool) time.Time
}

// settings are read from the environment.
type settings struct {
	hour, min  int
	keep       int
	projectDir string
}

func loadSettings(getenv func(string) string) (settings, error) {
	var s settings
	at := getenv("BACKUP_AT")
	if at == "" {
		at = "03:00"
	}
	var err error
	if s.hour, s.min, err = schedule.ParseAt(at); err != nil {
		return s, fmt.Errorf("BACKUP_AT: %w", err)
	}
	s.keep = 14
	if k := getenv("BACKUP_KEEP"); k != "" {
		if s.keep, err = strconv.Atoi(k); err != nil || s.keep < 1 {
			return s, fmt.Errorf("BACKUP_KEEP=%q: want a whole number of at least 1", k)
		}
	}
	if s.projectDir = getenv("BACKUP_PROJECT_DIR"); s.projectDir == "" {
		return s, errors.New("BACKUP_PROJECT_DIR is not set (the checkout's path)")
	}
	return s, nil
}

func setup() (settings, deps, *log.Logger, error) {
	logger := log.New(os.Stderr, "backup: ", log.LstdFlags)
	s, err := loadSettings(os.Getenv)
	if err != nil {
		return s, deps{}, logger, err
	}
	r := run.Exec{}
	return s, deps{
		Compose:    compose.Client{R: r, Dir: s.projectDir},
		R:          r,
		ProjectDir: s.projectDir,
		BackupDir:  backupDir,
		PublicDir:  publicDir,
		Keep:       s.keep,
		LockWait:   lockWait,
		Now:        time.Now,
		Log:        logger,
	}, logger, nil
}

// runNow is `backup now`: one backup, whether or not the service is on.
func runNow() int {
	_, d, logger, err := setup()
	if err != nil {
		logger.Print(err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	startStopped(ctx, d)
	if err := runOnce(ctx, d); err != nil {
		return 1
	}
	return 0
}

// runRestore is `backup restore`.
func runRestore(args []string) int {
	_, d, logger, err := setup()
	if err != nil {
		logger.Print(err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := restore(ctx, d, args, os.Stdout); err != nil {
		logger.Print(err)
		if errors.Is(err, flag.ErrHelp) {
			return 2
		}
		return 1
	}
	return 0
}

// restore checks a backup and, unless --verify-only, puts it back under
// the checkout's lock. It leaves the stopped services stopped: the Makefile
// runs `make up` afterwards.
func restore(ctx context.Context, d deps, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("restore", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	verifyOnly := flags.Bool("verify-only", false, "only check the backup against its manifest")
	part := flags.String("part", "", "restore only this part: db or a snapshot name")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	if flags.NArg() > 1 {
		return fmt.Errorf("restore: want at most one backup name, got %s", strings.Join(flags.Args(), " "))
	}
	name, err := pickBackup(d.BackupDir, flags.Arg(0))
	if err != nil {
		return err
	}
	dir := filepath.Join(d.BackupDir, name)

	if *verifyOnly {
		m, err := snapshot.Verify(dir)
		if err != nil {
			return fmt.Errorf("backup %s: %w", name, err)
		}
		// A bad PART is caught here, before the Makefile asks to go on.
		if *part != "" {
			if err := snapshot.CheckPart(ctx, d.Compose, m, *part); err != nil {
				return fmt.Errorf("restore %s from %s: %w", *part, name, err)
			}
		}
		fmt.Fprintf(out, "%s %s\n", name, m.Created.UTC().Format(time.RFC3339))
		return nil
	}

	unlock, err := lock.Lock(ctx, filepath.Join(d.ProjectDir, ".deploy"), d.LockWait)
	if err != nil {
		return err
	}
	defer unlock()
	what := "everything"
	if *part != "" {
		what = *part
	}
	d.Log.Printf("restoring %s from %s", what, name)
	if err := snapshot.Restore(ctx, d.Compose, dir, *part); err != nil {
		return fmt.Errorf("restore %s from %s: %w", what, name, err)
	}
	d.Log.Printf("restored %s from %s", what, name)
	return nil
}

// pickBackup is the named complete backup, or the newest when name is "".
func pickBackup(dir, name string) (string, error) {
	names, err := snapshot.List(dir)
	if err != nil {
		return "", err
	}
	if name == "" {
		if len(names) == 0 {
			return "", fmt.Errorf("no complete backup in %s", dir)
		}
		return names[len(names)-1], nil
	}
	for _, n := range names {
		if n == name {
			return n, nil
		}
	}
	return "", fmt.Errorf("no complete backup named %q in %s", name, dir)
}

// runLoop is `backup run`: back up every night until stopped.
func runLoop() int {
	s, d, logger, err := setup()
	if err != nil {
		logger.Print(err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Catch up soon when the last good backup is older than the latest BACKUP_AT.
	last, err := newest(d.BackupDir)
	if err != nil {
		logger.Printf("reading backups: %v", err)
	}
	next := schedule.NextRun(d.Now(), s.hour, s.min, last.created)
	if err := writeStartStatus(d, next); err != nil {
		logger.Printf("status: %v", err)
	}
	d.Next = func(ok bool) time.Time {
		next = nextAfter(d.Now(), s.hour, s.min, ok)
		return next
	}
	if err := os.WriteFile(readyFile, nil, 0o644); err != nil {
		logger.Printf("ready: %v", err)
	}
	startStopped(ctx, d)
	logger.Printf("backing up %s every night at %02d:%02d, keeping %d", d.ProjectDir, s.hour, s.min, d.Keep)
	for {
		logger.Printf("next backup at %s", next.Format("2006-01-02 15:04 MST"))
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(time.Until(next)):
		}
		_ = runOnce(ctx, d) // logged and in the status; Next set the next time
		if ctx.Err() != nil {
			return 0
		}
	}
}

// nextAfter is when to back up after an attempt at now: the next hour:min
// after a success, an hour later after a failure.
func nextAfter(now time.Time, hour, min int, ok bool) time.Time {
	if !ok {
		return now.Add(retryWait)
	}
	return schedule.NextRun(now, hour, min, now)
}

// runOnce takes one backup under the checkout's lock and writes the status.
// The error is also logged and in the status.
func runOnce(ctx context.Context, d deps) error {
	start := d.Now()
	res, err := take(ctx, d)
	s := status.Status{LastAttempt: start.UTC(), Result: "ok"}
	if err != nil {
		d.Log.Printf("backup failed: %v", err)
		s.Result, s.Error = "failed", err.Error()
		last, lerr := newest(d.BackupDir)
		if lerr != nil {
			d.Log.Printf("reading backups: %v", lerr)
		}
		last.fill(&s)
	} else {
		d.Log.Printf("backed up to %s (%d bytes, %d kept)", res.Dir, res.Size, res.Kept)
		created := res.Manifest.Created
		s.LastSuccess, s.SizeBytes, s.Kept = &created, res.Size, res.Kept
	}
	if d.Next != nil {
		next := d.Next(err == nil)
		s.NextRun = &next
	}
	if werr := status.Write(d.PublicDir, s); werr != nil {
		d.Log.Printf("status: %v", werr)
	}
	return err
}

// take is one backup under the lock. A cancelled Take still starts the
// services it stopped (snapshot.Take does that itself), so ctx is passed
// through and a SIGTERM stops the backup quickly.
func take(ctx context.Context, d deps) (snapshot.Result, error) {
	unlock, err := lock.Lock(ctx, filepath.Join(d.ProjectDir, ".deploy"), d.LockWait)
	if err != nil {
		return snapshot.Result{}, err
	}
	defer unlock()
	return snapshot.Take(ctx, d.Compose, d.BackupDir, commit(ctx, d), d.Keep, d.Now, stoppedFile(d))
}

func stoppedFile(d deps) string { return filepath.Join(d.ProjectDir, ".deploy", stoppedName) }

// startStopped starts the services an earlier backup stopped for a copy
// and never started again (the container or the server died during it).
// It takes the lock only when there is something to start, so a deploy or
// restore under way isn't undone. Errors are logged: the backup goes on.
func startStopped(ctx context.Context, d deps) {
	path := stoppedFile(d)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return
	}
	unlock, err := lock.Lock(ctx, filepath.Join(d.ProjectDir, ".deploy"), d.LockWait)
	if err != nil {
		d.Log.Printf("starting services an earlier backup stopped: %v", err)
		return
	}
	defer unlock()
	started, err := snapshot.StartStopped(ctx, d.Compose, path)
	if len(started) > 0 {
		d.Log.Printf("started %s, stopped by an earlier backup that didn't finish", strings.Join(started, ", "))
	}
	if err != nil {
		d.Log.Printf("starting services an earlier backup stopped: %v", err)
	}
}

// commit is the checkout's HEAD, or "" when git can't tell.
func commit(ctx context.Context, d deps) string {
	out, err := d.R.Run(ctx, d.ProjectDir, nil, "git", "-C", d.ProjectDir, "rev-parse", "HEAD")
	if err != nil {
		d.Log.Printf("commit: %v", err)
		return ""
	}
	return strings.TrimSpace(string(out))
}

// writeStartStatus tells the dashboard the service is on before the first
// backup: the status on file (or one read from the backups) with next.
func writeStartStatus(d deps, next time.Time) error {
	s, err := status.Read(d.PublicDir)
	if err != nil {
		last, lerr := newest(d.BackupDir)
		if lerr != nil {
			return lerr
		}
		s = status.Status{}
		if !last.created.IsZero() {
			s.LastAttempt, s.Result = last.created, "ok"
		}
		last.fill(&s)
	}
	s.NextRun = &next
	return status.Write(d.PublicDir, s)
}

// lastBackup is the newest complete backup; zero when there is none.
type lastBackup struct {
	created time.Time
	size    int64
	kept    int
}

// fill puts the newest backup into a status.
func (l lastBackup) fill(s *status.Status) {
	if l.created.IsZero() {
		s.LastSuccess = nil
	} else {
		c := l.created
		s.LastSuccess = &c
	}
	s.SizeBytes, s.Kept = l.size, l.kept
}

// newest reads the newest complete backup's manifest.
func newest(dir string) (lastBackup, error) {
	names, err := snapshot.List(dir)
	if err != nil || len(names) == 0 {
		return lastBackup{}, err
	}
	m, err := snapshot.ReadManifest(filepath.Join(dir, names[len(names)-1], "manifest.json"))
	if err != nil {
		return lastBackup{kept: len(names)}, err
	}
	l := lastBackup{created: m.Created, kept: len(names)}
	for _, f := range m.Files {
		l.size += f.Size
	}
	return l, nil
}
