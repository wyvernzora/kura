//go:build e2e

package e2e_test

import (
	"testing"
	"time"

	dockercontainer "github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// TestProbeNeverRunsWithoutLimits starts the library image where seccomp
// refuses Landlock. The same command runs by itself, but not in the private
// mode of the service.
func TestProbeNeverRunsWithoutLimits(t *testing.T) {
	buildProductImages(t)
	container, err := testcontainers.Run(t.Context(), libraryImage,
		testcontainers.WithEntrypoint("/bin/sh", "-c"),
		testcontainers.WithCmd(`/bin/echo the command ran
kura-library-manager restricted-probe /etc/alpine-release /bin/echo the command ran 2>/dev/null
echo "exit $?"`),
		testcontainers.WithHostConfigModifier(func(hostConfig *dockercontainer.HostConfig) {
			hostConfig.SecurityOpt = []string{`seccomp={"defaultAction":"SCMP_ACT_ALLOW","syscalls":[{"names":["landlock_create_ruleset","landlock_add_rule","landlock_restrict_self"],"action":"SCMP_ACT_ERRNO"}]}`}
		}),
		testcontainers.WithWaitStrategy(wait.ForExit().WithExitTimeout(time.Minute)),
	)
	if err != nil {
		t.Fatalf("start the library image: %v", err)
	}
	registerContainer(t, t.Context(), "library-manager without Landlock", container)
	const want = "the command ran\nexit 125\n"
	if output := containerLogs(t, t.Context(), container); output != want {
		t.Errorf("output = %q, want %q", output, want)
	}
}
