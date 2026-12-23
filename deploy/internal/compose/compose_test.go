package compose

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func homeserver(t *testing.T) Project {
	t.Helper()
	b, err := os.ReadFile("testdata/homeserver.json")
	require.NoError(t, err)
	p, err := Parse(b, "/code/repos/Homeserver")
	require.NoError(t, err)
	return p
}

func TestParseHomeserver(t *testing.T) {
	p := homeserver(t)
	assert.Equal(t, "homeserver", p.Name)
	nginx := p.Services["nginx"]
	var sources []string
	for _, m := range nginx.Mounts {
		sources = append(sources, m.Source)
	}
	assert.Contains(t, sources, "nginx/sites")
	assert.Contains(t, sources, "www/html")
	assert.True(t, nginx.Healthcheck)
	assert.Equal(t, "nginx -s reload -c /etc/nginx/main/nginx.conf", nginx.Labels["homeserver.reload"])
	assert.True(t, nginx.LongRunning())

	assert.Equal(t, "auth", p.Services["auth"].BuildContext)
	assert.True(t, p.Services["auth"].Healthcheck)
	assert.False(t, p.Services["certs"].LongRunning())
	assert.Equal(t, "720h", p.Services["certs"].Labels["homeserver.every"])
	assert.Equal(t, "postgres", p.Services["db"].Labels["homeserver.backup"])
	assert.Contains(t, p.Services["nginx"].DependsOn, "certs")
	assert.NotEmpty(t, p.Services["auth"].Raw)
	assert.NotContains(t, string(p.Services["nginx"].Raw), "/code/repos/Homeserver", "raw sources relative too")
}

func TestOrder(t *testing.T) {
	order := homeserver(t).Order()
	pos := map[string]int{}
	for i, s := range order {
		pos[s] = i
	}
	assert.Less(t, pos["certs"], pos["nginx"])
	assert.Less(t, pos["db"], pos["db-setup"])
	assert.Less(t, pos["db-setup"], pos["auth"])
	assert.Less(t, pos["auth"], pos["nginx"])
	assert.Len(t, order, len(homeserver(t).Services))
}

func TestLint(t *testing.T) {
	noFiles := func(string) bool { return false }
	assert.Empty(t, Lint(homeserver(t), noFiles))
	p := Project{Services: map[string]Service{
		"web":   {Name: "web", Restart: "unless-stopped"},
		"once":  {Name: "once", Restart: "no"},
		"ok":    {Name: "ok", Restart: "always", Healthcheck: true},
		"skip":  {Name: "skip", Restart: "always", Labels: map[string]string{"homeserver.lint": "skip"}},
		"plain": {Name: "plain"},
	}}
	assert.Equal(t, []string{
		"service plain: long-running but has no healthcheck",
		"service web: long-running but has no healthcheck",
	}, Lint(p, noFiles))
}

func TestLintFileMounts(t *testing.T) {
	mounts := []Mount{
		{Type: "bind", Source: "conf/main.conf"},
		{Type: "bind", Source: "conf/sites"},
		{Type: "volume", Source: "data"},
	}
	p := Project{Services: map[string]Service{
		"proxy":   {Name: "proxy", Restart: "no", Mounts: mounts, Labels: map[string]string{"homeserver.reload": "nginx -s reload"}},
		"restart": {Name: "restart", Restart: "no", Mounts: mounts}, // recreated on change: a file is fine
	}}
	isFile := func(s string) bool { return s == "conf/main.conf" || s == "data" }
	assert.Equal(t, []string{
		"service proxy: reloads in place but mounts the single file conf/main.conf (mount its folder)",
	}, Lint(p, isFile))
}

func TestParseDisabledHealthcheck(t *testing.T) {
	p, err := Parse([]byte(`{"name":"x","services":{"a":{"image":"busybox","healthcheck":{"disable":true}}}}`), "/x")
	require.NoError(t, err)
	assert.False(t, p.Services["a"].Healthcheck)
}

func TestParseBuildPaths(t *testing.T) {
	p, err := Parse([]byte(`{"name":"x","services":{"web":{"build":{
		"context":"/x/web","dockerfile":"../docker/web.Dockerfile",
		"additional_contexts":{"shared":"/x/shared","img":"docker-image://alpine","svc":"service:base","remote":"https://example.com/x.git"}},
		"healthcheck":{"test":["CMD","true"]}}}}`), "/x")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"web", "docker/web.Dockerfile", "shared"}, p.Services["web"].BuildPaths)
}

// fakeRunner answers docker compose's config and ps for a fixture project.
type fakeRunner struct {
	config  string
	running map[string]bool
	calls   []string
}

func (r *fakeRunner) Run(ctx context.Context, dir string, stdin io.Reader, name string, args ...string) ([]byte, error) {
	cmd := strings.Join(args, " ")
	r.calls = append(r.calls, cmd)
	switch {
	case strings.Contains(cmd, " config "):
		return []byte(r.config), nil
	case strings.Contains(cmd, " build "):
		return nil, nil
	case strings.Contains(cmd, " ps "):
		svc := args[len(args)-1]
		if r.running[svc] {
			return []byte("abc123\n"), nil
		}
		return nil, nil
	}
	return nil, errors.New("unexpected command: " + cmd)
}

const profiledProject = `{"name":"hs","services":{
	"web":{"image":"web:1"},
	"backup":{"image":"backup:1","profiles":["backup"],"labels":{"homeserver.deploy":"when-running"}},
	"deployer":{"image":"deployer:1","profiles":["autodeploy"]}}}`

func TestParseProfiles(t *testing.T) {
	p, err := Parse([]byte(profiledProject), "/x")
	require.NoError(t, err)
	assert.Equal(t, []string{"backup"}, p.Services["backup"].Profiles)
	assert.Empty(t, p.Services["web"].Profiles)
	assert.Equal(t, []string{"backup"}, p.OptIn(), "profiled and labelled only")
}

func TestConfigKeepsRunningOptInProfileOnly(t *testing.T) {
	for _, tc := range []struct {
		name    string
		running map[string]bool
		want    []string
	}{
		{"backup running", map[string]bool{"backup": true}, []string{"backup", "web"}},
		{"backup stopped", map[string]bool{}, []string{"web"}},
		{"deployer running, no label", map[string]bool{"deployer": true}, []string{"web"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{config: profiledProject, running: tc.running}
			p, err := Client{R: r, Dir: "/x"}.Config(context.Background())
			require.NoError(t, err)
			assert.Equal(t, tc.want, p.Order())
			assert.Contains(t, r.calls[0], "--profile * config --format json")
		})
	}
}

func TestConfigUsesTheOptInSetOnceRead(t *testing.T) {
	r := &fakeRunner{config: profiledProject, running: map[string]bool{"backup": true}}
	c := &Client{R: r, Dir: "/x"}
	require.NoError(t, c.RefreshOptIn(context.Background()))
	assert.Equal(t, map[string]bool{"backup": true}, c.OptIn)

	r.running["backup"] = false // stopped since: the set read earlier still holds
	r.calls = nil
	p, err := c.Config(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"backup", "web"}, p.Order())
	assert.Len(t, r.calls, 1, "no ps: the set is already known")
}

func TestComposeEnablesRunningOptInProfiles(t *testing.T) {
	r := &fakeRunner{config: profiledProject, running: map[string]bool{"backup": true}}
	c := &Client{R: r, Dir: "/x"}
	require.NoError(t, c.RefreshOptIn(context.Background()))
	assert.Equal(t, []string{"backup"}, c.OptInProfiles)
	r.calls = nil
	require.NoError(t, c.Build(context.Background(), "web"))
	assert.Equal(t, []string{"compose --project-directory /x -f /x/docker-compose.yaml --profile backup build web"}, r.calls)

	r.running["backup"] = false
	require.NoError(t, c.RefreshOptIn(context.Background()))
	r.calls = nil
	require.NoError(t, c.Build(context.Background(), "web"))
	assert.Equal(t, []string{"compose --project-directory /x -f /x/docker-compose.yaml build web"}, r.calls, "a stopped one isn't enabled")
}
