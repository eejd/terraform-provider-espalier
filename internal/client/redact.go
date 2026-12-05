package client

import (
	"strings"
)

// Redacted replaces secret values in anything that can reach a diagnostic.
const Redacted = "[REDACTED]"

// minScrubLength is the shortest value scrubbed out of free text (the CLI's
// standard error): shorter ones would garble unrelated words. They are
// always redacted in argument lists.
const minScrubLength = 4

// secretFlags take a value that may be a secret: environment variables and
// build arguments as KEY=value, and the credentials of registry commands.
var secretFlags = map[string]bool{
	"--env":               true,
	"-e":                  true,
	"--build-arg":         true,
	"--password":          true,
	"--registry-password": true,
	"--token":             true,
	"--secret":            true,
}

// RedactArgs returns args with the values of secret-bearing flags replaced:
// `--env KEY=value` becomes `--env KEY=[REDACTED]`, other flags' values
// become `[REDACTED]`. It never modifies args.
func RedactArgs(args []string) []string {
	out := make([]string, len(args))
	copy(out, args)
	for i := 0; i < len(out); i++ {
		flag, inline, hasInline := strings.Cut(out[i], "=")
		if !secretFlags[flag] || !strings.HasPrefix(out[i], "-") {
			continue
		}
		if hasInline {
			out[i] = flag + "=" + redactValue(flag, inline)
			continue
		}
		if i+1 < len(out) {
			out[i+1] = redactValue(flag, out[i+1])
			i++
		}
	}
	return out
}

// redactValue keeps the key of a KEY=value pair, which says what was set but
// not to what.
func redactValue(flag, value string) string {
	if flag == "--env" || flag == "-e" || flag == "--build-arg" {
		if key, _, ok := strings.Cut(value, "="); ok {
			return key + "=" + Redacted
		}
		return value // KEY alone takes its value from the environment of the caller
	}
	return Redacted
}

// SecretValues returns the values args pass in secret-bearing flags, for
// RedactText.
func SecretValues(args []string) []string {
	var secrets []string
	for i := 0; i < len(args); i++ {
		flag, inline, hasInline := strings.Cut(args[i], "=")
		if !secretFlags[flag] || !strings.HasPrefix(args[i], "-") {
			continue
		}
		value := inline
		if !hasInline {
			if i+1 >= len(args) {
				break
			}
			value = args[i+1]
			i++
		}
		if flag == "--env" || flag == "-e" || flag == "--build-arg" {
			_, v, ok := strings.Cut(value, "=")
			if !ok {
				continue
			}
			value = v
		}
		secrets = append(secrets, value)
	}
	return secrets
}

// RedactText replaces each secret in text. Secrets shorter than
// minScrubLength are left, to keep the text readable.
func RedactText(text string, secrets ...string) string {
	for _, s := range secrets {
		if len(s) >= minScrubLength {
			text = strings.ReplaceAll(text, s, Redacted)
		}
	}
	return text
}
