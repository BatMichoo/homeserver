// Package selfupdate replaces the running deployer with the checkout's
// version, from a short-lived helper container (`deploy self-update`) the
// deployer starts after deploying a change to itself. The helper waits
// for the deployer's Poll to end (the state lock), builds the new image,
// swaps the container, and swaps back to the previous image when the new
// deployer doesn't report in. It leaves its result in
// .deploy/self-update.json for the deployer to record.
package selfupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BatMichoo/homeserver/deploy/internal/run"
)

// Service is the deployer's compose service.
const Service = "deployer"

// Result is .deploy/self-update.json.
type Result struct {
	At      time.Time `json:"at"`
	OK      bool      `json:"ok"`
	Message string    `json:"message"`
}

// Updater does one swap.
type Updater struct {
	R        run.Runner
	Dir      string // the checkout
	StateDir string // Dir/.deploy
	Lock     func() (func(), error)
	Now      func() time.Time
	Sleep    func(time.Duration)
	Wait     time.Duration // how long the new deployer has to report in
	Every    time.Duration // how often to look
}

func (u *Updater) compose(ctx context.Context, args ...string) ([]byte, error) {
	full := append([]string{"compose", "--project-directory", u.Dir, "-f", filepath.Join(u.Dir, "docker-compose.yaml"),
		"--profile", "autodeploy"}, args...)
	return u.R.Run(ctx, u.Dir, nil, "docker", full...)
}

// running is the deployer container's image id, and its status; "" when
// there is none.
func (u *Updater) running(ctx context.Context, format string) ([]string, error) {
	id, err := u.compose(ctx, "ps", "-q", Service)
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(id))
	if len(ids) == 0 {
		return nil, nil
	}
	out, err := u.R.Run(ctx, u.Dir, nil, "docker", "inspect", "--format", format, ids[0])
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimSpace(string(out)), "\t"), nil
}

// Run swaps the deployer; the error says why it didn't (the result file
// says so too).
func (u *Updater) Run(ctx context.Context) error {
	unlock, err := u.Lock()
	if err != nil {
		return u.done(false, "waiting for the deployer to finish: "+err.Error())
	}
	locked := true
	release := func() {
		if locked {
			unlock()
			locked = false
		}
	}
	defer release()

	cur, err := u.running(ctx, "{{.Image}}\t{{.Config.Image}}")
	if err != nil || len(cur) != 2 {
		return u.done(false, fmt.Sprintf("finding the running deployer: %v", err))
	}
	oldID, name := cur[0], repo(cur[1])
	previous := name + ":previous"
	if _, err := u.R.Run(ctx, u.Dir, nil, "docker", "image", "tag", oldID, previous); err != nil {
		return u.done(false, "keeping the previous deployer: "+err.Error())
	}
	if _, err := u.compose(ctx, "build", Service); err != nil {
		return u.done(false, "building the new deployer: "+err.Error())
	}
	started := u.Now()
	if _, err := u.compose(ctx, "up", "-d", "--no-deps", "--no-build", Service); err != nil {
		return u.goBack(ctx, previous, name, "starting the new deployer: "+err.Error())
	}
	// The new deployer takes the lock for its first round.
	release()

	for deadline := started.Add(u.Wait); ; {
		if u.reported(ctx, oldID, started) {
			return u.done(true, "running the new deployer")
		}
		if !u.Now().Before(deadline) {
			break
		}
		u.Sleep(u.Every)
	}
	return u.goBack(ctx, previous, name, fmt.Sprintf("the new deployer didn't report within %s", u.Wait))
}

// reported: the deployer container runs a new image and has written
// status.json since it was started.
func (u *Updater) reported(ctx context.Context, oldID string, since time.Time) bool {
	cur, err := u.running(ctx, "{{.Image}}\t{{.State.Status}}")
	if err != nil || len(cur) != 2 || cur[0] == oldID || cur[1] != "running" {
		return false
	}
	b, err := os.ReadFile(filepath.Join(u.StateDir, "public", "status.json"))
	if err != nil {
		return false
	}
	var s struct {
		UpdatedAt time.Time `json:"updated_at"`
	}
	if json.Unmarshal(b, &s) != nil {
		return false
	}
	return !s.UpdatedAt.Before(since.Truncate(time.Second))
}

// goBack puts the previous deployer back. The result is written first, so
// the deployer it starts records it.
func (u *Updater) goBack(ctx context.Context, previous, name, why string) error {
	msg := why + "; back on the previous deployer"
	if err := u.write(Result{At: u.Now().UTC(), OK: false, Message: msg}); err != nil {
		return err
	}
	var errs []error
	if _, err := u.R.Run(ctx, u.Dir, nil, "docker", "image", "tag", previous, name); err != nil {
		errs = append(errs, err)
	} else if _, err := u.compose(ctx, "up", "-d", "--no-deps", "--no-build", "--force-recreate", Service); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		msg = why + "; and the previous deployer couldn't be put back (" + err.Error() + "): run make autodeploy"
		_ = u.write(Result{At: u.Now().UTC(), OK: false, Message: msg})
	}
	return errors.New(msg)
}

func (u *Updater) done(ok bool, msg string) error {
	if err := u.write(Result{At: u.Now().UTC(), OK: ok, Message: msg}); err != nil {
		return err
	}
	if !ok {
		return errors.New(msg)
	}
	return nil
}

func (u *Updater) write(r Result) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	path := filepath.Join(u.StateDir, "self-update.json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// repo is an image reference without its tag ("homeserver-deployer:latest"
// is "homeserver-deployer"; a registry port's colon stays).
func repo(ref string) string {
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[:i]
	}
	return ref
}
