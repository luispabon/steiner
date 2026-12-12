package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// MXC policy constants mirror the pinned mxc-policy template.
const (
	mxcPolicyVersion     = "1.0.0"
	mxcPolicyContainment = "processcontainer"
)

// mxcPolicyInput holds the per-call inputs for one MXC policy document.
type mxcPolicyInput struct {
	// Cwd is the sandboxed command's working directory.
	Cwd string
	// Env is the complete child environment; MXC inherits nothing else.
	Env []string
	// ReadWrite and ReadOnly are absolute Windows path grants.
	ReadWrite, ReadOnly []string
}

// mxcPolicy is the MXC processcontainer policy document. There is
// deliberately no timeout: sandboxed calls are bounded by Steiner's own tool
// timeouts, and an MXC default would cut long builds short.
type mxcPolicy struct {
	Version          string              `json:"version"`
	Containment      string              `json:"containment"`
	Lifecycle        mxcPolicyLifecycle  `json:"lifecycle"`
	Process          mxcPolicyProcess    `json:"process"`
	Filesystem       mxcPolicyFilesystem `json:"filesystem"`
	Network          mxcPolicyNetwork    `json:"network"`
	UI               mxcPolicyUI         `json:"ui"`
	ProcessContainer mxcPolicyContainer  `json:"processContainer"`
}

type mxcPolicyLifecycle struct {
	DestroyOnExit bool `json:"destroyOnExit"`
}

type mxcPolicyProcess struct {
	Cwd               string   `json:"cwd"`
	Env               []string `json:"env"`
	InheritDefaultEnv bool     `json:"inheritDefaultEnv"`
}

type mxcPolicyFilesystem struct {
	ReadWrite []string `json:"readwritePaths"`
	ReadOnly  []string `json:"readonlyPaths"`
	Denied    []string `json:"deniedPaths"`
}

type mxcPolicyNetwork struct {
	Egress  mxcPolicyEgress  `json:"egress"`
	Ingress mxcPolicyIngress `json:"ingress"`
}

type mxcPolicyEgress struct {
	Default string `json:"default"`
}

type mxcPolicyIngress struct {
	Default      string `json:"default"`
	HostLoopback string `json:"hostLoopback"`
}

type mxcPolicyUI struct {
	Disable bool `json:"disable"`
}

type mxcPolicyContainer struct {
	LeastPrivilege bool     `json:"leastPrivilege"`
	Capabilities   []string `json:"capabilities"`
}

// buildMXCPolicy renders the MXC policy JSON for one sandboxed call. It
// validates path syntax only and never touches the filesystem, so it behaves
// identically on every OS; canonical resolution and nesting checks belong to
// the caller's grant validator.
func buildMXCPolicy(in mxcPolicyInput) ([]byte, error) {
	if err := validateWindowsAbsPath(in.Cwd); err != nil {
		return nil, fmt.Errorf("mxc policy cwd: %w", err)
	}
	readWrite, err := mxcPolicyGrants("readwrite", in.ReadWrite)
	if err != nil {
		return nil, err
	}
	readOnly, err := mxcPolicyGrants("readonly", in.ReadOnly)
	if err != nil {
		return nil, err
	}
	if err := checkDistinctGrants(readWrite, readOnly); err != nil {
		return nil, err
	}
	env := in.Env
	if env == nil {
		env = []string{}
	}
	policy := mxcPolicy{
		Version:     mxcPolicyVersion,
		Containment: mxcPolicyContainment,
		Lifecycle:   mxcPolicyLifecycle{DestroyOnExit: true},
		Process:     mxcPolicyProcess{Cwd: in.Cwd, Env: env, InheritDefaultEnv: false},
		Filesystem:  mxcPolicyFilesystem{ReadWrite: readWrite, ReadOnly: readOnly, Denied: []string{}},
		Network: mxcPolicyNetwork{
			Egress:  mxcPolicyEgress{Default: "allow"},
			Ingress: mxcPolicyIngress{Default: "deny", HostLoopback: "allow"},
		},
		UI:               mxcPolicyUI{Disable: false},
		ProcessContainer: mxcPolicyContainer{LeastPrivilege: false, Capabilities: []string{"internetClient"}},
	}
	data, err := json.MarshalIndent(policy, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode mxc policy: %w", err)
	}
	return append(data, '\n'), nil
}

func mxcPolicyGrants(label string, paths []string) ([]string, error) {
	for _, path := range paths {
		if err := validateWindowsAbsPath(path); err != nil {
			return nil, fmt.Errorf("mxc policy %s path: %w", label, err)
		}
	}
	if len(paths) == 0 {
		// Policy lists are always arrays, never null.
		return []string{}, nil
	}
	return dedupeWindowsPaths(paths), nil
}

// checkDistinctGrants rejects a path granted both writable and read-only: MXC
// would apply one of the two, so the policy must say exactly one.
func checkDistinctGrants(readWrite, readOnly []string) error {
	seen := make(map[string]string, len(readWrite))
	for _, path := range readWrite {
		seen[windowsPathKey(path)] = path
	}
	for _, path := range readOnly {
		if first, ok := seen[windowsPathKey(path)]; ok {
			return fmt.Errorf("mxc policy path %q is both readwrite and readonly (also %q)", path, first)
		}
	}
	return nil
}

// validateWindowsAbsPath reports whether p is an absolute Windows path: a
// drive path (C:\...) or a UNC share (\\server\share...), plus the
// extended-length drive and UNC forms (\\?\C:\..., \\?\UNC\...) that
// final paths from GetFinalPathNameByHandle use. Win32 device namespaces
// (\\.\..., and \\?\ forms that are not drive or UNC), "." and ".."
// components, and empty interior components are rejected so one target cannot
// be spelled two ways. It checks syntax only and never touches the filesystem.
func validateWindowsAbsPath(p string) error {
	if p == "" {
		return errors.New("path is empty")
	}
	normalized := strings.ReplaceAll(p, "/", `\`)
	root, ok := windowsVolumeRoot(normalized)
	if !ok {
		return fmt.Errorf("path %q is not an absolute drive or UNC path", p)
	}
	tail := ""
	if len(normalized) > len(root) {
		tail = normalized[len(root):]
	}
	if tail == "" {
		// The volume root itself, with or without its trailing separator.
		return nil
	}
	// One trailing separator terminates a directory path.
	tail = strings.TrimSuffix(tail, `\`)
	if tail == "" {
		return fmt.Errorf("path %q has an empty path component", p)
	}
	for _, part := range strings.Split(tail, `\`) {
		switch part {
		case "":
			return fmt.Errorf("path %q has an empty path component", p)
		case ".", "..":
			return fmt.Errorf("path %q has a %q path component", p, part)
		}
	}
	return nil
}

// windowsVolumeRoot returns the volume root of an absolute Windows path: "C:\"
// for drive paths and "\\server\share\" for UNC shares, keeping any
// extended-length prefix. ok is false for relative or incomplete paths and for
// Win32 device namespaces such as `\\.\pipe\x`.
func windowsVolumeRoot(p string) (string, bool) {
	normalized := strings.ReplaceAll(p, "/", `\`)
	prefix := ""
	switch {
	case strings.HasPrefix(normalized, `\\?\UNC\`):
		prefix, normalized = `\\?\UNC\`, normalized[len(`\\?\UNC\`):]
	case strings.HasPrefix(normalized, `\\?\`):
		prefix, normalized = `\\?\`, normalized[len(`\\?\`):]
	}
	if root, ok := windowsDriveRoot(normalized); ok {
		return prefix + root, true
	}
	if prefix == `\\?\` {
		return "", false
	}
	if prefix == "" {
		if !strings.HasPrefix(normalized, `\\`) {
			return "", false
		}
		prefix, normalized = `\\`, normalized[2:]
	}
	parts := strings.SplitN(normalized, `\`, 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", false
	}
	// "." and "?" open Win32 device namespaces (\\.\pipe\x), not UNC shares.
	if parts[0] == "." || parts[0] == "?" {
		return "", false
	}
	return prefix + parts[0] + `\` + parts[1] + `\`, true
}

// windowsDriveRoot returns "C:\" for a path body that starts with a drive
// designator followed by a separator.
func windowsDriveRoot(p string) (string, bool) {
	if len(p) < 3 || !isWindowsDriveLetter(p[0]) || p[1] != ':' || p[2] != '\\' {
		return "", false
	}
	return string(p[0]) + `:\`, true
}

func isWindowsDriveLetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// cleanWindowsPath normalizes a Windows grant path: forward slashes become
// backslashes and a trailing separator is dropped unless the path is the
// volume root itself.
func cleanWindowsPath(p string) string {
	cleaned := strings.ReplaceAll(p, "/", `\`)
	root, ok := windowsVolumeRoot(cleaned)
	if !ok {
		return cleaned
	}
	if len(cleaned) < len(root) {
		// A UNC share written without its trailing separator.
		return root
	}
	return root + strings.Trim(cleaned[len(root):], `\`)
}

// windowsPathKey is the comparison form for dedupe and overlap checks: case
// folded, separators and root spelling normalized, with a recognized
// extended-length prefix stripped so a path and its \\?\ alias compare equal.
// The strip applies to this key only; policy and grant lists keep the spelling
// they were given.
func windowsPathKey(p string) string {
	return strings.ToLower(plainWindowsPath(cleanWindowsPath(p)))
}

// plainWindowsPath strips a recognized extended-length prefix: \\?\C:\x
// becomes C:\x and \\?\UNC\server\share\x becomes \\server\share\x.
func plainWindowsPath(p string) string {
	switch {
	case strings.HasPrefix(p, `\\?\UNC\`):
		return `\\` + p[len(`\\?\UNC\`):]
	case strings.HasPrefix(p, `\\?\`):
		return p[len(`\\?\`):]
	}
	return p
}

// dedupeWindowsPaths cleans, case-insensitively de-duplicates and sorts paths
// so the policy and grant lists are deterministic.
func dedupeWindowsPaths(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		cleaned := cleanWindowsPath(path)
		key := windowsPathKey(cleaned)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, cleaned)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i]) < strings.ToLower(out[j]) })
	return out
}

// joinWindowsPath appends name to a Windows directory path.
func joinWindowsPath(dir, name string) string {
	return strings.TrimRight(cleanWindowsPath(dir), `\`) + `\` + name
}
