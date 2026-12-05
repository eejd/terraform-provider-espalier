package client

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const secret = "s3cr3t-token-value"

// What a failed command shows must not carry the secrets it was given: env
// values, build arguments and credentials, nor the command of a container.
func TestExitErrorRedactsSecrets(t *testing.T) {
	exit := &ExitError{
		Args: []string{
			"create", "--name", "web", "--env", "API_KEY=" + secret, "-e", "OTHER=" + secret + "-2",
			"--env=INLINE=" + secret + "-3", "--build-arg", "TOKEN=" + secret + "-4",
			"--password", secret + "-5", "--label", "a=b", "busybox:1.37",
		},
		Code:   1,
		Stderr: "invalid value API_KEY=" + secret + " and " + secret + "-2, " + secret + "-3, " + secret + "-4, " + secret + "-5",
	}
	got := exit.Error()
	if strings.Contains(got, secret) {
		t.Errorf("secret in error text: %s", got)
	}
	for _, keep := range []string{"--env API_KEY=" + Redacted, "-e OTHER=" + Redacted, "--env=INLINE=" + Redacted, "--build-arg TOKEN=" + Redacted, "--password " + Redacted, "--label a=b", "exit 1"} {
		if !strings.Contains(got, keep) {
			t.Errorf("error text lost %q: %s", keep, got)
		}
	}
	if strings.Join(exit.Args, " ") == strings.Join(RedactArgs(exit.Args), " ") {
		t.Error("RedactArgs changed nothing")
	}
	if !strings.Contains(strings.Join(exit.Args, " "), secret) {
		t.Error("the error's own arguments were modified")
	}
}

// Short values are not scrubbed from text, so it stays readable; they are
// still redacted in arguments.
func TestRedactTextKeepsShortValues(t *testing.T) {
	if got := RedactText("the 1 and abcd", "1", "abcd"); got != "the 1 and "+Redacted {
		t.Errorf("got %q", got)
	}
	if got := RedactArgs([]string{"--env", "A=1"}); got[1] != "A="+Redacted {
		t.Errorf("got %q", got)
	}
	if got := RedactArgs([]string{"--env", "FROM_ENVIRONMENT"}); got[1] != "FROM_ENVIRONMENT" {
		t.Errorf("got %q", got)
	}
}

// CreateContainer shows the command line up to the image, not the process,
// which may carry secrets as arguments; the environment is redacted.
func TestCreateContainerErrorIsSafe(t *testing.T) {
	run := func(_ context.Context, args ...string) ([]byte, error) {
		return nil, &ExitError{Args: args, Code: 1, Stderr: "no such image; argument curl -H 'Authorization: " + secret + "' and API_KEY=" + secret + "-env"}
	}
	err := CLI{Run: run}.CreateContainer(context.Background(), ContainerSpec{
		Name: "web", Image: "busybox:1.37",
		Env:        map[string]string{"API_KEY": secret + "-env"},
		Entrypoint: []string{"/bin/sh", "-c"},
		Command:    []string{"curl -H 'Authorization: " + secret + "'"},
	})
	var exit *ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("got %v, want an *ExitError", err)
	}
	got := err.Error()
	if strings.Contains(got, secret) {
		t.Errorf("secret in error text: %s", got)
	}
	if !strings.Contains(got, "busybox:1.37 "+Redacted) || !strings.Contains(got, "API_KEY="+Redacted) {
		t.Errorf("unexpected error text: %s", got)
	}
}

// Values passed in the environment of the CLI (WithEnv) are scrubbed from
// its output too.
func TestExecRunnerScrubsContextEnvironment(t *testing.T) {
	ctx := WithEnv(context.Background(), "BUILD_SECRET="+secret)
	_, err := ExecRunner("/bin/sh")(ctx, "-c", `echo "boom $BUILD_SECRET" >&2; exit 3`)
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 3 {
		t.Fatalf("got %v, want exit 3", err)
	}
	if strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "boom "+Redacted) {
		t.Errorf("unexpected error text: %s", err)
	}
}

func TestPublishIPv6(t *testing.T) {
	var got string
	run := func(_ context.Context, args ...string) ([]byte, error) {
		got = strings.Join(args, " ")
		return nil, nil
	}
	err := CLI{Run: run}.CreateContainer(context.Background(), ContainerSpec{
		Name: "web", Image: "busybox:1.37",
		Ports: []Port{{HostIP: "::1", HostPort: 8080, ContainerPort: 80, Protocol: "tcp"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := "create --name web --publish [::1]:8080:80/tcp busybox:1.37"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
