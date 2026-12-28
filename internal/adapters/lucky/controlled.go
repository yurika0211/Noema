package lucky

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/yurika0211/lucky-agent/agent"
	"github.com/yurika0211/luckyagent-runtime/bootstrap"
	"github.com/yurika0211/luckyagent-runtime/config"
	"github.com/yurika0211/luckyagent-runtime/session"
	"github.com/yurika0211/luckyagent-runtime/tool"

	"github.com/yurika0211/Noema/internal/engine"
	"github.com/yurika0211/Noema/internal/paths"
)

// Controlled binds the same pinned Lucky loop to the minimal public component
// set. No SDK bootstrap, vault, MCP, schedulers, auto-approved or write tools.
type Controlled struct {
	home     string
	agent    *agent.Agent
	provider *turnProvider
	mu       sync.Mutex
	runs     map[string]context.CancelFunc
	wg       sync.WaitGroup
	closed   bool
}

func OpenControlled(cfg Config) (*Controlled, error) {
	u, err := url.Parse(cfg.APIBase)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || strings.ContainsAny(cfg.APIBase, "#\\") {
		return nil, errors.New("controlled mode requires an explicit model base URL without credentials, query or fragment")
	}
	ip, _ := netip.ParseAddr(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && ip.IsLoopback()) {
		return nil, errors.New("controlled model requires HTTPS or numeric loopback HTTP")
	}
	if strings.TrimSpace(cfg.HomeDir) == "" || strings.TrimSpace(cfg.Model) == "" || strings.TrimSpace(cfg.SystemPrompt) == "" || (cfg.Provider != "openai" && cfg.Provider != "openai-compatible") {
		return nil, engine.ErrInvalidRequest
	}
	home, err := paths.Resolve(cfg.HomeDir)
	if err != nil {
		return nil, err
	}
	home = filepath.Join(home, "controlled")
	for _, dir := range []string{home, filepath.Join(home, "sessions")} {
		if resolved, err := paths.Resolve(dir); err != nil || resolved != dir {
			return nil, errors.New("controlled directory is not isolated")
		}
	}
	if err := os.MkdirAll(home, 0700); err != nil {
		return nil, err
	}
	mgr, err := config.NewManagerWithDir(home)
	if err != nil {
		return nil, err
	}
	c := mgr.Get()
	c.Model, c.LlmProvider.Model = cfg.Model, cfg.Model
	c.StreamMode = string(agent.StreamModeNative)
	if err = mgr.Replace(c); err != nil {
		return nil, err
	}
	sessions, err := session.NewManager(filepath.Join(home, "sessions"))
	if err != nil {
		return nil, err
	}
	p := &turnProvider{url: strings.TrimRight(cfg.APIBase, "/") + "/chat/completions", key: cfg.APIKey, model: cfg.Model, soul: cfg.SystemPrompt, client: &http.Client{
		Timeout: 90 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 30 * time.Second},
	}}
	deps := &agent.Dependencies{Config: mgr, Sessions: sessions, Provider: bootstrap.ProviderRuntime{Provider: p}, Support: bootstrap.SupportRuntime{Tools: tool.NewRegistry()}}
	a, err := agent.NewWithDependencies(agent.Options{TakeOwnership: true}, deps)
	if err != nil {
		_ = deps.Close()
		return nil, err
	}
	return &Controlled{home: home, agent: a, provider: p, runs: make(map[string]context.CancelFunc)}, nil
}
func (a *Controlled) HomeDir() string { return a.home }
func (a *Controlled) Capabilities() engine.Capabilities {
	return engine.Capabilities{TextStream: true, CancelTurn: true, IsolatedHomeDir: true, HostContext: true, ControlledMemory: true}
}
func (a *Controlled) NewSession(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return "", engine.ErrUnsupported
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return a.agent.Sessions().Ensure("ctx_" + rand.Text()).ID, nil
}
func (a *Controlled) EraseSession(ctx context.Context, id string) error {
	if !a.CanEraseSession(id) {
		return engine.Unsupported("switch to matching engine for session erasure")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m := a.agent.Sessions()
	if _, found := m.Get(id); found {
		if err := m.Delete(id); err != nil {
			return err
		}
	}
	for _, suffix := range []string{"", ".md", ".meta.json"} {
		if _, err := os.Lstat(filepath.Join(a.home, "sessions", id+suffix)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("controlled transcript deletion unverified")
		}
	}
	return nil
}
func (a *Controlled) ResolveApproval(context.Context, engine.ApprovalDecision) error {
	return engine.Unsupported("approval_resolution")
}
func (a *Controlled) CancelTurn(_ context.Context, id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if cancel := a.runs[id]; cancel != nil {
		cancel()
		return nil
	}
	return engine.ErrNotFound
}
func (a *Controlled) Close() error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	for _, cancel := range a.runs {
		cancel()
	}
	a.mu.Unlock()
	a.wg.Wait()
	a.provider.client.CloseIdleConnections()
	return a.agent.Close()
}

func (a *Controlled) StartTurn(parent context.Context, r engine.RunRequest) (<-chan engine.RunEvent, error) {
	if strings.TrimSpace(r.Message) == "" || !strings.HasPrefix(r.SessionID, "ctx_") || (r.OwnerID != "" && r.OwnerID != "local") || (r.CharacterID != "" && r.CharacterID != "hiori") {
		return nil, engine.ErrInvalidRequest
	}
	if r.RunID == "" {
		r.RunID = "run_" + rand.Text()
	}
	ctx, cancel := context.WithCancel(context.WithValue(parent, turnKey{}, r))
	a.mu.Lock()
	if a.closed || a.runs[r.RunID] != nil {
		a.mu.Unlock()
		cancel()
		return nil, engine.ErrInvalidRequest
	}
	a.runs[r.RunID] = cancel
	a.wg.Add(1)
	a.mu.Unlock()
	release := func() { cancel(); a.mu.Lock(); delete(a.runs, r.RunID); a.mu.Unlock(); a.wg.Done() }
	cfg := agent.DefaultLoopConfig()
	cfg.RestrictTools = true
	cfg.AllowedTools = nil
	cfg.AutoApprove = false
	cfg.Source = "noema"
	cfg.RunID = r.RunID
	cfg.MaxIterations = 1
	cfg.Ephemeral = true
	in, err := a.agent.ChatWithSessionStreamWithLoopConfig(ctx, r.SessionID, r.Message, cfg)
	if err != nil {
		release()
		return nil, errors.New("controlled session unavailable")
	}
	out := make(chan engine.RunEvent, 16)
	go func() {
		defer close(out)
		defer release()
		// Drain native events on cancellation, so session leases do not outlive
		// the agent's final write and the Lucky stream producer cannot block.
		terminal := false
		for e := range in {
			if terminal || ctx.Err() != nil {
				continue
			}
			ev := engine.RunEvent{RunID: r.RunID, ClientRequestID: r.ClientRequestID, SessionID: r.SessionID}
			switch e.Type {
			case agent.ChatEventContent:
				ev.Type = engine.EventContent
				ev.Content = e.Content
			case agent.ChatEventDone:
				ev.Type = engine.EventDone
				ev.Content = e.Content
				terminal = true
			case agent.ChatEventError, agent.ChatEventApprovalRequired:
				ev.Type = engine.EventError
				ev.Err = errors.New("controlled turn failed")
				terminal = true
			default:
				continue
			}
			select {
			case out <- ev:
			case <-ctx.Done():
			}
		}
		if !terminal && ctx.Err() == nil {
			select {
			case out <- engine.RunEvent{Type: engine.EventError, RunID: r.RunID, Err: errors.New("incomplete controlled turn")}:
			case <-ctx.Done():
			}
		}
	}()
	return out, nil
}

var controlledID = regexp.MustCompile(`^ctx_[A-Z2-7]{26,64}$`)

func (a *Controlled) CanEraseSession(id string) bool {
	if !controlledID.MatchString(id) {
		return false
	}
	dir := filepath.Join(a.home, "sessions")
	real, err := paths.Resolve(dir)
	return err == nil && real == dir
}
func (a *Controlled) CheckSessionErasure(id string) error {
	if a.CanEraseSession(id) {
		if _, ok := a.agent.Sessions().Get(id); ok {
			return nil
		}
	}
	return engine.Unsupported("session_erasure_scope")
}
