package claudecli

import (
	"os"
	"slices"

	"github.com/A2gent/brute/internal/logging"
)

var privateArgFlags = map[string]string{
	"--append-system-prompt": "--append-system-prompt-file",
	"--mcp-config":           "--mcp-config",
}

// withPrivateArgs moves the system prompt and MCP config from argv to private files.
// WHY: `pkill -f <pattern>` matches the whole argv. Prompts mention scripts, tools
// and flags, so one agent cleaning up its own job killed every running Claude CLI.
// The MCP config also holds a bearer token that `ps` would show.
func withPrivateArgs(args []string) ([]string, func()) {
	out := slices.Clone(args)
	var paths []string
	for i := 0; i+1 < len(out); i++ {
		fileFlag, ok := privateArgFlags[out[i]]
		if !ok {
			continue
		}
		path, err := writePrivateFile(out[i+1])
		if err != nil {
			logging.Warn("Claude CLI %s value stays in argv: %v", out[i], err)
			continue
		}
		out[i], out[i+1] = fileFlag, path
		paths = append(paths, path)
		i++
	}
	return out, func() {
		for _, path := range paths {
			_ = os.Remove(path)
		}
	}
}

func writePrivateFile(content string) (string, error) {
	f, err := os.CreateTemp("", "claude-cli-*")
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(content)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// withoutPositionalPrompt drops the trailing `-- <prompt>` pair; the CLI then
// reads the prompt from stdin.
func withoutPositionalPrompt(args []string) []string {
	return args[:len(args)-2]
}
