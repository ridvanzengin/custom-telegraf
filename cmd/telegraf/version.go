package main

import (
	"fmt"
	"regexp"
	"runtime"
	"strings"
)

// Local replacements for the handful of github.com/influxdata/telegraf/internal
// helpers cmd/telegraf's copied entrypoint code used. Go's compiler forbids
// importing another module's internal/ packages from outside that module
// (verified directly), so this reimplements those few small pieces rather
// than depending on them. Logic mirrors telegraf/internal/internal.go
// (FormatFullVersion, ProductToken) as of v1.39.1.

// Set via LDFLAGS -X at build time, matching upstream's own convention.
var (
	Version = "unknown"
	Branch  = ""
	Commit  = ""
)

const Customized = " (custom-telegraf)"

var reGoVersion = regexp.MustCompile(`go(\d+\.\d+\.\d+).*`)

func FormatFullVersion() string {
	parts := []string{"Telegraf"}

	if Version != "" {
		parts = append(parts, Version)
	} else {
		parts = append(parts, "unknown")
	}

	if Branch != "" || Commit != "" {
		branch, commit := Branch, Commit
		if branch == "" {
			branch = "unknown"
		}
		if commit == "" {
			commit = "unknown"
		}
		parts = append(parts, fmt.Sprintf("(git: %s@%s)", branch, commit))
	}

	return strings.Join(parts, " ")
}

func ProductToken() string {
	goVersion := strings.TrimPrefix(runtime.Version(), "go")
	if g := reGoVersion.FindStringSubmatch(runtime.Version()); len(g) == 2 {
		goVersion = g[1]
	}
	return fmt.Sprintf("Telegraf/%s Go/%s", Version, goVersion)
}

// Contains mirrors telegraf/internal/choice.Contains — another
// internal/-only helper printer.go used (a plain linear membership check).
func Contains(choice string, choices []string) bool {
	for _, item := range choices {
		if item == choice {
			return true
		}
	}
	return false
}
