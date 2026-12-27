//go:build !e2e

package platform

import "testing"

func TestSkipTestAgents(t *testing.T) {
	for _, name := range []string{"agy", "codex"} {
		fake := "/tmp/run/" + TestAgentDir + "/" + name
		if !TestAgent([]string{fake}) || TestAgent([]string{"/usr/bin/" + name, fake}) || TestAgent(nil) || TestAgent([]string{"/tmp/" + TestAgentDir + "-other/" + name}) {
			t.Fatal(name)
		}
	}
}
