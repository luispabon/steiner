package sandbox

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// helperSetupExitCode is the exit status of a sandbox-launch setup failure. The
// helper reports every refusal before a child exists with this code, so a caller
// can tell a setup failure from the payload's own exit status.
const helperSetupExitCode = 125

// Launch helper flags and the separator that closes the metadata region.
const (
	launchFlagDesktop        = "--desktop"
	launchFlagPrivateStation = "--private-station"
	launchFlagInner          = "--inner"
	launchFlagStd            = "--std"
	launchFlagParent         = "--parent"
	launchFlagPolicySHA256   = "--policy-sha256"
	launchSeparator          = "--"

	launchDesktopStation = "WinSta0"
	launchSHA256HexLen   = 64
	launchStdHandleCount = 3
)

// launchArgs is the validated handoff from Steiner to its sandbox-launch helper.
// parseLaunchArgs accepts it and nothing else advances to Windows handle and
// process work; the values here are the only inputs that path trusts.
//
// Argv is the CreateProcess argument vector: the launcher path, the policy path,
// the payload separator, then the payload arguments verbatim.
type launchArgs struct {
	// Desktop is the window station and desktop to launch on, as
	// `WinSta0\<name>`. It is empty when PrivateStation is set.
	Desktop string
	// PrivateStation selects the private-station launch path instead of Desktop.
	PrivateStation bool
	// Inner reports that this process is the re-executed inner helper; StdHandles
	// then carries the transferred standard handles.
	Inner bool
	// StdHandles are the decimal handle values for stdin, stdout and stderr.
	StdHandles [3]uintptr
	// ParentPID and ParentCreated identify the parent to tie the child to; the
	// FILETIME guards against PID reuse.
	ParentPID     uint32
	ParentCreated uint64
	// PolicySHA256 is the lowercase hex SHA-256 the policy file must match.
	PolicySHA256 string
	// Argv is the launcher, policy, separator and payload, in that order.
	Argv []string
}

// launchValueFlags maps each value-carrying helper flag to its validating setter.
var launchValueFlags = map[string]func(*launchArgs, string) error{
	launchFlagDesktop:      (*launchArgs).setDesktop,
	launchFlagStd:          (*launchArgs).setStdHandles,
	launchFlagParent:       (*launchArgs).setParent,
	launchFlagPolicySHA256: (*launchArgs).setPolicySHA256,
}

// launchBoolFlags maps each valueless helper flag to its setter.
var launchBoolFlags = map[string]func(*launchArgs){
	launchFlagPrivateStation: (*launchArgs).setPrivateStation,
	launchFlagInner:          (*launchArgs).setInner,
}

// parseLaunchArgs validates the helper argument grammar:
//
//	(`--desktop` <WinSta0\name> | `--private-station`)
//	[`--inner` `--std` <h0>,<h1>,<h2>]
//	`--parent` <pid>:<creation FILETIME>
//	`--policy-sha256` <64 hex>
//	`--` <absolute launcher> <absolute policy> `--` <argv...>
//
// Flags may appear in any order before the first separator; the formatter emits
// the canonical order above. Numeric values are decimal and width-checked, and
// the launcher and policy paths are checked for Windows absolute syntax only:
// the handles behind them are opened and verified by the Windows helper.
// Payload arguments are never interpreted, so empty arguments, flags and further
// separators reach the payload unchanged.
func parseLaunchArgs(args []string) (launchArgs, error) {
	var a launchArgs
	seen := make(map[string]bool, len(launchValueFlags)+len(launchBoolFlags))
	i := 0
	for i < len(args) && args[i] != launchSeparator {
		flag := args[i]
		setValue, takesValue := launchValueFlags[flag]
		setBool, isBool := launchBoolFlags[flag]
		if !takesValue && !isBool {
			return launchArgs{}, fmt.Errorf("unknown launch argument %q before the %q separator", flag, launchSeparator)
		}
		if seen[flag] {
			return launchArgs{}, fmt.Errorf("duplicate %s", flag)
		}
		seen[flag] = true
		if isBool {
			setBool(&a)
			i++
			continue
		}
		value, next, err := launchFlagValue(args, i, flag)
		if err != nil {
			return launchArgs{}, err
		}
		if err := setValue(&a, value); err != nil {
			return launchArgs{}, err
		}
		i = next
	}

	if err := validateLaunchFlags(seen); err != nil {
		return launchArgs{}, err
	}
	argv, err := parseLaunchPositionals(args, i)
	if err != nil {
		return launchArgs{}, err
	}
	a.Argv = argv
	return a, nil
}

// validateLaunchFlags checks the flag presence and combinations the loop over
// the metadata region cannot decide on its own. Every route carries --parent and
// --policy-sha256: the helper's later stages need both, and a route that omits
// either must fail before it creates a child.
func validateLaunchFlags(seen map[string]bool) error {
	seenDesktop := seen[launchFlagDesktop]
	seenPrivate := seen[launchFlagPrivateStation]
	seenInner := seen[launchFlagInner]
	seenStd := seen[launchFlagStd]
	if seenDesktop && seenPrivate {
		return fmt.Errorf("%s cannot be combined with %s", launchFlagDesktop, launchFlagPrivateStation)
	}
	if !seenDesktop && !seenPrivate {
		return fmt.Errorf("missing %s or %s", launchFlagDesktop, launchFlagPrivateStation)
	}
	if seenInner != seenStd {
		return fmt.Errorf("%s and %s must be given together", launchFlagInner, launchFlagStd)
	}
	if seenInner && !seenPrivate {
		return fmt.Errorf("%s requires %s", launchFlagInner, launchFlagPrivateStation)
	}
	if !seen[launchFlagParent] {
		return fmt.Errorf("missing %s", launchFlagParent)
	}
	if !seen[launchFlagPolicySHA256] {
		return fmt.Errorf("missing %s", launchFlagPolicySHA256)
	}
	return nil
}

// parseLaunchPositionals parses the launcher path, the policy path and the
// verbatim payload that follow the metadata region, and returns the CreateProcess
// argument vector. i is the index of the launcher separator or of the end of args.
func parseLaunchPositionals(args []string, i int) ([]string, error) {
	if i >= len(args) {
		return nil, fmt.Errorf("missing %q before the launcher path", launchSeparator)
	}
	i++ // the launcher separator
	if i >= len(args) {
		return nil, fmt.Errorf("missing launcher path after %q", launchSeparator)
	}
	launcher := args[i]
	i++
	if i >= len(args) {
		return nil, fmt.Errorf("missing policy path after launcher %q", launcher)
	}
	policy := args[i]
	i++
	if i >= len(args) || args[i] != launchSeparator {
		return nil, fmt.Errorf("missing %q after policy path %q", launchSeparator, policy)
	}
	i++
	payload := args[i:]
	if len(payload) == 0 {
		return nil, fmt.Errorf("missing payload executable after %q", launchSeparator)
	}
	if payload[0] == "" {
		return nil, errors.New("payload executable is empty")
	}
	if err := validateWindowsAbsPath(launcher); err != nil {
		return nil, fmt.Errorf("launcher path: %w", err)
	}
	if err := validateWindowsAbsPath(policy); err != nil {
		return nil, fmt.Errorf("policy path: %w", err)
	}
	argv := make([]string, 0, len(payload)+3)
	argv = append(argv, launcher, policy, launchSeparator)
	return append(argv, payload...), nil
}

// formatLaunchArgs renders a parsed launchArgs back to helper arguments in the
// canonical flag order, with decimal numbers and Argv preserved verbatim. The
// result parses back to the same value.
func formatLaunchArgs(a launchArgs) []string {
	args := make([]string, 0, 8+len(a.Argv))
	if a.PrivateStation {
		args = append(args, launchFlagPrivateStation)
	} else {
		args = append(args, launchFlagDesktop, a.Desktop)
	}
	if a.Inner {
		args = append(args, launchFlagInner, launchFlagStd, formatLaunchStdHandles(a.StdHandles))
	}
	args = append(args,
		launchFlagParent,
		strconv.FormatUint(uint64(a.ParentPID), 10)+":"+strconv.FormatUint(a.ParentCreated, 10),
		launchFlagPolicySHA256, a.PolicySHA256,
		launchSeparator,
	)
	return append(args, a.Argv...)
}

// launchFlagValue returns the argument following the flag at args[i] and the
// index after it.
func launchFlagValue(args []string, i int, flag string) (string, int, error) {
	if i+1 >= len(args) {
		return "", i, fmt.Errorf("%s needs a value", flag)
	}
	return args[i+1], i + 2, nil
}

func (a *launchArgs) setDesktop(value string) error {
	desktop, err := parseLaunchDesktop(value)
	if err != nil {
		return err
	}
	a.Desktop = desktop
	return nil
}

func (a *launchArgs) setPrivateStation() { a.PrivateStation = true }

func (a *launchArgs) setInner() { a.Inner = true }

func (a *launchArgs) setStdHandles(value string) error {
	handles, err := parseLaunchStdHandles(value)
	if err != nil {
		return err
	}
	a.StdHandles = handles
	return nil
}

func (a *launchArgs) setParent(value string) error {
	pid, created, err := parseLaunchParent(value)
	if err != nil {
		return err
	}
	a.ParentPID, a.ParentCreated = pid, created
	return nil
}

func (a *launchArgs) setPolicySHA256(value string) error {
	digest, err := parseLaunchPolicySHA256(value)
	if err != nil {
		return err
	}
	a.PolicySHA256 = digest
	return nil
}

// parseLaunchDesktop accepts `WinSta0\<name>` with the station matched
// case-insensitively and exactly one desktop name. Ship a private station through
// --private-station instead: a station this parser never named is not a spelling
// the helper opens.
func parseLaunchDesktop(value string) (string, error) {
	station, name, ok := strings.Cut(value, `\`)
	if !ok || !strings.EqualFold(station, launchDesktopStation) {
		return "", fmt.Errorf("desktop %q is not %s\\<name>", value, launchDesktopStation)
	}
	if name == "" || strings.ContainsAny(name, `\/`) {
		return "", fmt.Errorf("desktop %q must name exactly one desktop", value)
	}
	return value, nil
}

// parseLaunchStdHandles parses three distinct decimal standard handles. Zero and
// the INVALID_HANDLE_VALUE sentinel are refused: both mean no inherited handle,
// which would silently give the payload its own console.
func parseLaunchStdHandles(value string) ([3]uintptr, error) {
	var handles [3]uintptr
	parts := strings.Split(value, ",")
	if len(parts) != launchStdHandleCount {
		return handles, fmt.Errorf("std handles %q must be %d comma-separated decimals", value, launchStdHandleCount)
	}
	maxHandle := ^uintptr(0)
	seen := make(map[uintptr]bool, launchStdHandleCount)
	for idx, part := range parts {
		n, err := strconv.ParseUint(part, 10, 64)
		if err != nil {
			return handles, fmt.Errorf("std handle %d %q is not a decimal handle value", idx, part)
		}
		if n > uint64(maxHandle) {
			return handles, fmt.Errorf("std handle %d %q exceeds the handle width", idx, part)
		}
		handle := uintptr(n)
		if handle == 0 || handle == maxHandle {
			return handles, fmt.Errorf("std handle %d %q is not an inheritable handle (0 and %d mean none)", idx, part, maxHandle)
		}
		if seen[handle] {
			return handles, fmt.Errorf("std handle %d %q duplicates an earlier handle", idx, part)
		}
		seen[handle] = true
		handles[idx] = handle
	}
	return handles, nil
}

// parseLaunchParent parses `<pid>:<creation FILETIME>`. Both values are decimal
// and must be nonzero: zero names no process, and a zero FILETIME would match a
// reused PID.
func parseLaunchParent(value string) (uint32, uint64, error) {
	pidPart, createdPart, ok := strings.Cut(value, ":")
	if !ok {
		return 0, 0, fmt.Errorf("parent %q is not <pid>:<creation FILETIME>", value)
	}
	pid, err := strconv.ParseUint(pidPart, 10, 32)
	if err != nil {
		return 0, 0, fmt.Errorf("parent pid %q is not a decimal 32-bit value", pidPart)
	}
	if pid == 0 {
		return 0, 0, errors.New("parent pid must be nonzero")
	}
	created, err := strconv.ParseUint(createdPart, 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("parent creation time %q is not a decimal 64-bit FILETIME", createdPart)
	}
	if created == 0 {
		return 0, 0, errors.New("parent creation time must be nonzero")
	}
	return uint32(pid), created, nil
}

// parseLaunchPolicySHA256 parses the 64 hex digits the policy file must hash to
// and stores them lowercase, so the helper compares against one spelling.
func parseLaunchPolicySHA256(value string) (string, error) {
	if len(value) != launchSHA256HexLen {
		return "", fmt.Errorf("policy sha256 %q is not %d hex digits", value, launchSHA256HexLen)
	}
	if _, err := hex.DecodeString(value); err != nil {
		return "", fmt.Errorf("policy sha256 %q is not %d hex digits", value, launchSHA256HexLen)
	}
	return strings.ToLower(value), nil
}

// formatLaunchStdHandles renders the standard handles as decimal values.
func formatLaunchStdHandles(handles [3]uintptr) string {
	parts := make([]string, len(handles))
	for idx, handle := range handles {
		parts[idx] = strconv.FormatUint(uint64(handle), 10)
	}
	return strings.Join(parts, ",")
}
