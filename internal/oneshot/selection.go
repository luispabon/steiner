package oneshot

import (
	"errors"
	"strings"
)

// RunMode identifies the oneshot action a validated RunSelection dispatches to.
type RunMode string

// RunMode constants are the actions ValidateSelection can return.
const (
	// RunModeTask runs a new oneshot task from the positional task text.
	RunModeTask RunMode = "task"
	// RunModeList lists resumable runs.
	RunModeList RunMode = "list"
	// RunModeResume resumes a saved run by ID.
	RunModeResume RunMode = "resume"
	// RunModeResolve records a manual closeout resolution for a saved run.
	RunModeResolve RunMode = "resolve"
)

// RunSelection is the oneshot CLI's flag and argument state as one value.
// The *Set fields carry cobra's Changed semantics: they report that a flag was
// supplied, whatever its value, except RetrySet which also requires Retry.
type RunSelection struct {
	List       bool
	ResumeSet  bool
	ResolveSet bool
	URLSet     bool
	RetrySet   bool
	Retry      bool
	Task       string
	// TaskArgs reports whether positional arguments were supplied. --list
	// rejects even an empty task argument, while --resume and --resolve
	// conflict only with a non-empty task.
	TaskArgs   bool
	ResumeID   string
	ResolveID  string
	ResolveURL string
}

// ValidateSelection enforces the oneshot flag combinations and returns the
// mode to dispatch to. Error text and precedence are the CLI's contract: the
// resolve outcome rules are checked before any mode conflict.
func ValidateSelection(sel RunSelection) (RunMode, error) {
	if err := validateOutcomeFlags(sel); err != nil {
		return "", err
	}
	switch {
	case sel.List:
		if err := validateListSelection(sel); err != nil {
			return "", err
		}
		return RunModeList, nil
	case sel.ResumeSet:
		if err := validateResumeSelection(sel); err != nil {
			return "", err
		}
		return RunModeResume, nil
	case sel.ResolveSet:
		if err := validateResolveSelection(sel); err != nil {
			return "", err
		}
		return RunModeResolve, nil
	}
	if sel.Task == "" {
		return "", errors.New("oneshot requires a task, --resume <id>, --list, or --resolve <id>")
	}
	return RunModeTask, nil
}

// validateOutcomeFlags checks the --url and --retry pair, which must accompany
// a --resolve.
func validateOutcomeFlags(sel RunSelection) error {
	if sel.URLSet && sel.RetrySet {
		return errors.New("--url cannot be combined with --retry")
	}
	if sel.URLSet && !sel.ResolveSet {
		return errors.New("--url requires --resolve")
	}
	if sel.RetrySet && !sel.ResolveSet {
		return errors.New("--retry requires --resolve")
	}
	return nil
}

func validateListSelection(sel RunSelection) error {
	if sel.ResumeSet {
		return errors.New("--list cannot be combined with --resume")
	}
	if sel.ResolveSet {
		return errors.New("--list cannot be combined with --resolve")
	}
	if sel.TaskArgs {
		return errors.New("--list does not take a task")
	}
	return nil
}

func validateResumeSelection(sel RunSelection) error {
	if sel.ResolveSet {
		return errors.New("--resume cannot be combined with --resolve")
	}
	if sel.Task != "" {
		return errors.New("--resume cannot be combined with a task")
	}
	if strings.TrimSpace(sel.ResumeID) == "" {
		return errors.New("--resume requires a run id")
	}
	return nil
}

func validateResolveSelection(sel RunSelection) error {
	if sel.Task != "" {
		return errors.New("--resolve cannot be combined with a task")
	}
	if sel.URLSet == sel.RetrySet {
		return errors.New("--resolve requires exactly one of --url or --retry")
	}
	return nil
}
