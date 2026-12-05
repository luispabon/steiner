package config

import (
	"fmt"
)

func validateModesConfig(problems *validationProblems, cfg ModesConfig) {
	switch cfg.Default {
	case ExecutionModePlan, ExecutionModeBuild:
		return
	default:
		problems.addUnsafe(fmt.Sprintf("modes.default %q is not supported (valid: %q, %q)", cfg.Default, ExecutionModePlan, ExecutionModeBuild))
	}
}
