package sandbox

import (
	"reflect"
	"testing"
)

func TestSandboxEnvScopedAppendsGitConfig(t *testing.T) {
	if got := FilterEnv([]string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=user.name", "GIT_CONFIG_VALUE_0=test"}, EnvPolicy{}); len(got) != 0 {
		t.Fatalf("generic FilterEnv passed Git config entries: %v", got)
	}
	for _, test := range []struct {
		name        string
		input, want []string
	}{
		{name: "empty", input: []string{"PATH=/bin"}, want: []string{"PATH=/bin", "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=gc.auto", "GIT_CONFIG_VALUE_0=0", "GIT_CONFIG_KEY_1=maintenance.auto", "GIT_CONFIG_VALUE_1=false"}},
		{name: "existing", input: []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=user.name", "GIT_CONFIG_VALUE_0=test"}, want: []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=user.name", "GIT_CONFIG_VALUE_0=test", "GIT_CONFIG_COUNT=3", "GIT_CONFIG_KEY_1=gc.auto", "GIT_CONFIG_VALUE_1=0", "GIT_CONFIG_KEY_2=maintenance.auto", "GIT_CONFIG_VALUE_2=false"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := sandboxEnv(test.input, test.input, true); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("sandboxEnv = %v, want %v", got, test.want)
			}
		})
	}
	input := []string{"PATH=/bin", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=user.name", "GIT_CONFIG_VALUE_0=test"}
	if got := sandboxEnv(input, input, false); !reflect.DeepEqual(got, input) {
		t.Fatalf("unscoped env changed: %v", got)
	}
}
