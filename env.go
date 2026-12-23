package goichi

import (
	"os"
	"strings"
)

// MustEnv returns the environment variable name and panics when it is not set,
// empty or only spaces: for a secret the app must not run without.
func MustEnv(name string) string {
	v := os.Getenv(name)
	if strings.TrimSpace(v) == "" {
		panic("goichi: environment variable " + name + " is not set or empty")
	}
	return v
}
