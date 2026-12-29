// Package joboutput defines the workstation and server delivery contract.
package joboutput

import (
	"regexp"
	"strings"
)

const (
	MaxFiles = 10
	MaxBytes = 32 << 20
	MaxTotal = 64 << 20
	Type     = "delivery"
)

var namePattern = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} ._+()（）-]*$`)

func ValidName(name string) bool {
	return len(name) <= 180 && namePattern.MatchString(name) && !strings.Contains(name, "..") && strings.TrimRight(name, " .") == name
}
func SignedName(name string) string { return "delivery:" + name }
