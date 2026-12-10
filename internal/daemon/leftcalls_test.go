package daemon

import (
	"slices"
	"testing"

	"github.com/samsar/attn/internal/provider/exe"
)

// Only an orphan leading its own group whose argv is a provider call's is
// left by a dead attn: not one whose attn runs, not one in another's
// group, not the user's own ssh to exe.dev, and not a master of attn's.
func TestLeftCalls(t *testing.T) {
	const call = "/usr/bin/ssh -T -o BatchMode=yes -o ConnectTimeout=15 -o ConnectionAttempts=1 -o ServerAliveInterval=15 -o ServerAliveCountMax=3 " +
		"-o ControlMaster=no -o ControlPath=none -o ForwardAgent=no -o ForwardX11=no -o ClearAllForwardings=yes -o PermitLocalCommand=no " +
		"-o RemoteCommand=none -o RequestTTY=no -o LogLevel=ERROR"
	ps := "" +
		" 4101     1  4101 " + call + " -- exe.dev ls --group=tag --json\n" +
		" 4102     1  4102 " + call + " -F /tmp/attn-test/ssh_config -- exe.dev new --json --no-email --tag=attn-c-0123456789ab --name=sb1-3fa9c2\n" +
		" 4103   812  4103 " + call + " -- exe.dev ls --group=tag --json\n" +
		" 4104     1  4101 " + call + " -- exe.dev rm --json sb1\n" +
		" 4105     1  4105 /usr/bin/ssh exe.dev ls --json\n" +
		" 4106     1  4106 /usr/bin/ssh -T -o BatchMode=yes -o ControlMaster=auto -o ControlPersist=10m -- vm+box@vm.exe.xyz\n" +
		"    1     0     1 /sbin/launchd\n" +
		"garbage\n"
	if got := leftCalls([]byte(ps), exe.IsCall); !slices.Equal(got, []int{4101, 4102}) {
		t.Errorf("left calls %v, want 4101 and 4102", got)
	}
}
