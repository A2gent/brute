package antigravitycli

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/A2gent/brute/internal/llm"
	"github.com/A2gent/brute/internal/logging"
)

const (
	defaultPersistentIdle         = 10 * time.Minute
	defaultPersistentMaxProcesses = 4
)

var persistentPool = struct {
	sync.Mutex
	processes map[string]*persistentProcess
	fallback  map[string]bool
}{
	processes: make(map[string]*persistentProcess),
	fallback:  make(map[string]bool),
}

type persistentLine struct {
	text string
	err  error
}

type persistentProcess struct {
	cmd                 *exec.Cmd
	stdin               io.WriteCloser
	lines               chan persistentLine
	stop, done          chan struct{}
	stopOnce            sync.Once
	revokeOnce          sync.Once
	revoke              func()
	stderr              *limitedBuffer
	fingerprint         [32]byte
	cursor              string
	model               string
	hasBridge           bool
	lastCumulativeUsage *usageInfo
	busy                bool
	idle                *time.Timer
	lastUsed            time.Time
}

func persistentKey(opts Options, sessionID string) string {
	data, _ := json.Marshal([]string{opts.Identity, opts.Executable, opts.WorkDir, sessionID})
	return string(data)
}

func (c *Client) persistentEnabled(req *llm.ChatRequest) bool {
	return runtime.GOOS != "windows" && c.options.Persistent && !c.options.NoSessionPersistence && strings.TrimSpace(req.SessionID) != ""
}

func (c *Client) persistentMaxProcesses() int {
	if c.options.PersistentMaxProcesses > 0 {
		return c.options.PersistentMaxProcesses
	}
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("AAGENT_ANTIGRAVITY_CLI_PERSISTENT_MAX"))); err == nil && n > 0 {
		return n
	}
	return defaultPersistentMaxProcesses
}

func reservePersistentSlot(max int) bool {
	for len(persistentPool.processes) >= max {
		var oldestKey string
		var oldest *persistentProcess
		for key, p := range persistentPool.processes {
			if !p.busy && (oldest == nil || p.lastUsed.Before(oldest.lastUsed)) {
				oldestKey, oldest = key, p
			}
		}
		if oldest == nil {
			return false
		}
		delete(persistentPool.processes, oldestKey)
		if oldest.idle != nil {
			oldest.idle.Stop()
		}
		oldest.close()
	}
	return true
}

func (c *Client) persistentFingerprint(ctx context.Context, model string) [32]byte {
	data, _ := json.Marshal(struct {
		Executable       string
		WorkDir          string
		Model            string
		SkipPermissions  bool
		Bridge           bool
		BridgeGeneration string
		Identity         string
		SessionID        string
	}{
		Executable:       c.options.Executable,
		WorkDir:          c.options.WorkDir,
		Model:            model,
		SkipPermissions:  c.options.SkipPermissions,
		Bridge:           c.options.MCPBridge != nil,
		BridgeGeneration: c.options.MCPBridgeGeneration,
		Identity:         c.options.Identity,
		SessionID:        llm.SessionIDFromContext(ctx),
	})
	return sha256.Sum256(data)
}

func (p *persistentProcess) close() {
	p.stopOnce.Do(func() {
		close(p.stop)
		p.revokeOnce.Do(p.revoke)
		select {
		case <-p.done:
		default:
			killCommand(p.cmd)
		}
		_ = p.stdin.Close()
	})
	<-p.done
}

func ClosePersistentProcesses() {
	persistentPool.Lock()
	processes := persistentPool.processes
	persistentPool.processes = make(map[string]*persistentProcess)
	persistentPool.fallback = make(map[string]bool)
	for _, p := range processes {
		if p.idle != nil {
			p.idle.Stop()
		}
	}
	persistentPool.Unlock()
	for _, p := range processes {
		p.close()
	}
}

func buildStreamInput(prompt string) ([]byte, error) {
	payload := struct {
		Event   string `json:"event"`
		Message struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"message"`
	}{
		Event: "user",
	}
	payload.Message.Role = "user"
	payload.Message.Content = prompt
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func (c *Client) buildPersistentArgs(model, resumeID string) []string {
	args := []string{"--input-format", "stream-json", "--output-format", "stream-json"}
	if resumeID != "" {
		args = append(args, "--conversation", resumeID)
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	if c.options.SkipPermissions {
		args = append(args, "--dangerously-skip-permissions")
	}
	return args
}

func (c *Client) startPersistent(ctx context.Context, req *llm.ChatRequest, model, resumeID string, fingerprint [32]byte) (*persistentProcess, error) {
	agyPath, err := ResolveExecutable(c.options.Executable)
	if err != nil {
		return nil, err
	}
	bridgeCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	if sessionID, _ := ctx.Value("session_id").(string); strings.TrimSpace(sessionID) == "" {
		bridgeCtx = context.WithValue(bridgeCtx, "session_id", req.SessionID)
	}
	bridge := c.newMCPBridgeInvocation(bridgeCtx, agyPath)
	revoke := func() {
		cancel()
		bridge.revoke()
	}

	cmd := exec.Command(agyPath, c.buildPersistentArgs(model, resumeID)...)
	cmd.Dir = c.options.WorkDir
	cmd.Env = llm.EnvWithSessionID(append(os.Environ(), bridge.env...), llm.SessionIDFromContext(ctx))
	configurePersistentCommand(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		revoke()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		revoke()
		return nil, err
	}
	stderr := &limitedBuffer{limit: defaultMaxOutputBytes}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		revoke()
		return nil, err
	}
	p := &persistentProcess{
		cmd:         cmd,
		stdin:       stdin,
		lines:       make(chan persistentLine, 32),
		stop:        make(chan struct{}),
		done:        make(chan struct{}),
		revoke:      revoke,
		stderr:      stderr,
		fingerprint: fingerprint,
		hasBridge:   len(bridge.env) > 0,
		busy:        true,
	}
	go func() {
		defer close(p.done)
		defer p.revokeOnce.Do(p.revoke)
		defer close(p.lines)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64*1024), defaultMaxOutputBytes)
		for scanner.Scan() {
			select {
			case p.lines <- persistentLine{text: scanner.Text()}:
			case <-p.stop:
				_ = cmd.Wait()
				return
			}
		}
		scanErr := scanner.Err()
		if scanErr != nil {
			killCommand(cmd)
		}
		waitErr := cmd.Wait()
		if scanErr == nil {
			scanErr = waitErr
		}
		if scanErr == nil {
			scanErr = io.EOF
		}
		select {
		case p.lines <- persistentLine{err: scanErr}:
		case <-p.stop:
		}
	}()
	return p, nil
}

func (c *Client) chatPersistent(ctx context.Context, req *llm.ChatRequest, model, resumeID string, onEvent func(llm.StreamEvent) error) (*llm.ChatResponse, error, bool) {
	if err := ctx.Err(); err != nil {
		return nil, err, true
	}
	key := persistentKey(c.options, req.SessionID)
	fingerprint := c.persistentFingerprint(ctx, model)
	wantCursor := cursorToken(req.ProviderSessionCursor)

	persistentPool.Lock()
	if persistentPool.fallback[key] {
		persistentPool.Unlock()
		return nil, nil, false
	}
	p := persistentPool.processes[key]
	if p != nil && p.busy {
		persistentPool.Unlock()
		return nil, llm.UnsafeForRetry(fmt.Errorf("Antigravity CLI session already has an active turn")), true
	}
	if p != nil {
		dead := false
		select {
		case <-p.done:
			dead = true
		default:
		}
		if dead || p.fingerprint != fingerprint || p.cursor == "" || resumeID == "" || p.cursor != wantCursor {
			delete(persistentPool.processes, key)
			if p.idle != nil {
				p.idle.Stop()
			}
			p.close()
			p = nil
		}
	}
	if p == nil && !reservePersistentSlot(c.persistentMaxProcesses()) {
		persistentPool.Unlock()
		return nil, nil, false
	}
	reused := false
	if p == nil {
		var err error
		p, err = c.startPersistent(ctx, req, model, resumeID, fingerprint)
		if err != nil {
			persistentPool.Unlock()
			logging.Warn("Persistent Antigravity startup failed; using spawn transport: %v", err)
			return nil, nil, false
		}
		persistentPool.processes[key] = p
	} else {
		p.busy = true
		if p.idle != nil {
			p.idle.Stop()
		}
		reused = true
	}
	persistentPool.Unlock()

	success := false
	retryFreshResume := false
	defer func() {
		persistentPool.Lock()
		if success {
			p.busy = false
			p.lastUsed = time.Now()
			idle := c.options.PersistentIdleTimeout
			if idle <= 0 {
				idle = defaultPersistentIdle
			}
			p.idle = time.AfterFunc(idle, func() {
				persistentPool.Lock()
				if persistentPool.processes[key] != p || p.busy {
					persistentPool.Unlock()
					return
				}
				delete(persistentPool.processes, key)
				persistentPool.Unlock()
				p.close()
			})
		} else {
			if persistentPool.processes[key] == p {
				delete(persistentPool.processes, key)
			}
			if ctx.Err() == nil && !retryFreshResume {
				persistentPool.fallback[key] = true
				time.AfterFunc(defaultPersistentIdle, func() {
					persistentPool.Lock()
					delete(persistentPool.fallback, key)
					persistentPool.Unlock()
				})
			}
		}
		persistentPool.Unlock()
		if !success {
			p.close()
		}
	}()

	rawMessages := messagesFor(req, resumeID)
	stagedMessages, removeImages, err := stageImages(rawMessages)
	if err != nil {
		return nil, err, true
	}
	defer removeImages()

	payload, err := buildStreamInput(promptFor(req, stagedMessages, resumeID, p.hasBridge))
	if err != nil {
		return nil, err, true
	}

	cancelDone := make(chan struct{})
	stopCancel := context.AfterFunc(ctx, func() {
		p.close()
		close(cancelDone)
	})
	var detachOnce sync.Once
	detach := func() {
		detachOnce.Do(func() {
			if !stopCancel() {
				<-cancelDone
			}
		})
	}
	defer detach()

	if _, err = p.stdin.Write(payload); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err(), true
		}
		return nil, llm.UnsafeForRetry(fmt.Errorf("persistent Antigravity stdin: %w", err)), true
	}

	state := newStreamState(onEvent)
	state.sessionID, _ = ctx.Value("session_id").(string)
	state.model = p.model
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err(), true
		case line, ok := <-p.lines:
			if !ok || line.err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err(), true
				}
				if state.result != nil {
					break
				}
				return nil, llm.UnsafeForRetry(fmt.Errorf("persistent Antigravity stream ended before result: %v", line.err)), true
			}
			if err := state.handleLine([]byte(line.text)); err != nil {
				return nil, llm.UnsafeForRetry(err), true
			}
			if state.result == nil {
				continue
			}
		}
		resp, finishErr := state.finish(nil, p.stderr.String(), p.lastCumulativeUsage)
		if finishErr != nil {
			if !reused && resumeID != "" && len(state.tools) == 0 && ctx.Err() == nil && isResumeError(finishErr) {
				retryFreshResume = true
				return nil, finishErr, true
			}
			return nil, llm.UnsafeForRetry(finishErr), true
		}
		detach()
		if ctx.Err() != nil {
			return nil, ctx.Err(), true
		}
		if state.model != "" {
			p.model = state.model
		}
		if state.result != nil && state.result.Usage != nil {
			copied := *state.result.Usage
			p.lastCumulativeUsage = &copied
		}
		p.cursor = c.sessionCursor(model, resp.ResponseID)
		resp.ProviderSessionCursor = p.cursor
		success = true
		return resp, nil, true
	}
}
