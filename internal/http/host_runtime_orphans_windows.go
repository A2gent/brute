package http

import (
	"context"
	"fmt"
	"os/exec"
	"time"
)

// Windows never reparents: a dead parent's pid stays recorded (and may be
// reused). Report ppid 1 when the parent is gone or started after the child,
// matching the unix "reparented to init" signal reapHostAgentPIDFile expects.
const inspectHostProcessScript = `[Console]::OutputEncoding = [Text.Encoding]::UTF8
$p = Get-CimInstance Win32_Process -Filter "ProcessId=%d"
if (-not $p) { exit 1 }
$q = Get-CimInstance Win32_Process -Filter "ProcessId=$($p.ParentProcessId)"
$ppid = if (-not $q -or $q.CreationDate -gt $p.CreationDate) { 1 } else { $p.ParentProcessId }
"$ppid $($p.CommandLine)"`

func inspectHostProcessOS(pid int) (int, string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", fmt.Sprintf(inspectHostProcessScript, pid)).Output()
	if err != nil {
		return 0, "", false
	}
	return parseInspectOutput(string(out))
}
