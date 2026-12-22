package system

import (
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContainerAndEnvironmentDetection(t *testing.T) {
	for _, tc := range []struct {
		name, path, data string
		want             bool
	}{
		{"dockerenv", "/.dockerenv", "", true},
		{"containerenv", "/run/.containerenv", "", true},
		{"cgroup docker", "/proc/1/cgroup", "0::/docker/abc", true},
		{"cgroup containerd", "/proc/1/cgroup", "0::/system.slice/containerd.service", true},
		{"cgroup kubepods", "/proc/1/cgroup", "12:cpuset:/kubepods/podabc", true},
		{"cgroup plain", "/proc/1/cgroup", "0::/system.slice/sshd.service", false},
		{"bare host", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			if tc.path != "" {
				require.NoError(t, afero.WriteFile(fs, tc.path, []byte(tc.data), 0o644))
			}
			assert.Equal(t, tc.want, IsRunningInContainer(fs))
		})
	}

	fs := afero.NewMemMapFs()
	assert.Equal(t, EnvironmentCLI, DetectEnvironment(fs, false))
	require.NoError(t, afero.WriteFile(fs, "/.dockerenv", nil, 0o644))
	assert.Equal(t, EnvironmentDesktop, DetectEnvironment(fs, true))
	assert.Equal(t, EnvironmentDocker, DetectEnvironment(fs, false))
}

func TestUpgradeInstructionsAndCommands(t *testing.T) {
	for _, tc := range []struct {
		env  Environment
		want string
	}{
		{EnvironmentDocker, "docker pull"},
		{EnvironmentDocker, dockerImageRef},
		{EnvironmentDesktop, "releases"},
		{EnvironmentCLI, "javinizer upgrade"},
		{EnvironmentCLI, "brew upgrade javinizer"},
	} {
		assert.Contains(t, UpgradeInstructions(tc.env), tc.want)
	}

	assert.Nil(t, UpgradeCommands(EnvironmentDesktop, "darwin", false, "", "manual"))
	assert.Nil(t, UpgradeCommands(EnvironmentCLI, "darwin", true, "v9.9.9-rc1", "homebrew"))
	assert.Nil(t, UpgradeCommands(EnvironmentCLI, "darwin", true, "v9.9.9-rc1", "scoop"))

	for _, tc := range []struct {
		env        Environment
		goos       string
		prerelease bool
		tag        string
		wantKeys   []string
		wantFirst  string
	}{
		{EnvironmentDocker, "linux", false, "", []string{"docker_pull", "docker_compose"}, "docker pull " + dockerImageRef + ":latest"},
		{EnvironmentDocker, "linux", false, "v1.4.0", []string{"docker_pull", "docker_compose"}, "docker pull " + dockerImageRef + ":v1.4.0"},
		{EnvironmentDocker, "linux", true, "v9.9.9-rc1", []string{"docker_pull"}, "docker pull " + dockerImageRef + ":v9.9.9-rc1"},
		{EnvironmentCLI, "darwin", false, "", []string{"cli_binary", "homebrew"}, "javinizer upgrade"},
		{EnvironmentCLI, "linux", false, "", []string{"cli_binary", "homebrew"}, "javinizer upgrade"},
		{EnvironmentCLI, "windows", false, "", []string{"cli_binary", "scoop"}, "javinizer upgrade"},
		{EnvironmentCLI, "freebsd", false, "", []string{"cli_binary"}, "javinizer upgrade"},
		{EnvironmentCLI, "darwin", true, "v9.9.9-rc1", []string{"cli_binary"}, "javinizer upgrade --prerelease"},
	} {
		got := UpgradeCommands(tc.env, tc.goos, tc.prerelease, tc.tag, "manual")
		keys := make([]string, len(got))
		for i, c := range got {
			keys[i] = c.Key
		}
		assert.Equal(t, tc.wantKeys, keys)
		assert.Equal(t, tc.wantFirst, got[0].Command)
	}

	for _, env := range []Environment{EnvironmentCLI, EnvironmentDocker} {
		for _, cmd := range UpgradeCommands(env, runtime.GOOS, false, "", "manual") {
			assert.NotEmpty(t, cmd.Key)
			assert.NotEmpty(t, cmd.Command)
			assert.False(t, strings.Contains(cmd.Command, "\n"))
		}
	}
}
