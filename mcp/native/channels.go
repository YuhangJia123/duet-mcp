package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/buerka/codex-mcp/internal/jobs"
	"github.com/buerka/codex-mcp/internal/session"
	"github.com/buerka/codex-mcp/internal/worker"
)

const defaultProxyProbeHost = "www.gstatic.com:443"

// channelRouter coordinates sequential channel slot selection, cross-process
// rate-limit cooldowns, fail-closed reverse-proxy gates, and session stickiness.
type channelRouter struct {
	mu        sync.Mutex
	home      string
	now       func() time.Time
	probeFn   func(ChannelConfig) bool
	cooldowns map[string]time.Time
	sticky    map[string]string
}

func newChannelRouter(home string) *channelRouter {
	return &channelRouter{
		home:      home,
		now:       time.Now,
		probeFn:   probeChannelProxy,
		cooldowns: make(map[string]time.Time),
		sticky:    make(map[string]string),
	}
}

func (r *channelRouter) proxyReady(ch ChannelConfig) bool {
	if ch.RequireProxy == "" {
		return true
	}
	if r != nil && r.probeFn != nil {
		return r.probeFn(ch)
	}
	return probeChannelProxy(ch)
}

func leaseFileAlive(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var lease struct {
		PID     int `json:"pid"`
		SSHDPID int `json:"sshd_pid"`
	}
	if err := json.Unmarshal(b, &lease); err != nil {
		return false
	}
	if lease.PID > 0 && !pidAlive(lease.PID) {
		return false
	}
	if lease.SSHDPID > 0 && !pidAlive(lease.SSHDPID) {
		return false
	}
	return lease.PID > 0 || lease.SSHDPID > 0
}

// probeChannelProxy verifies that the required reverse proxy tunnel is actively
// forwarding traffic end-to-end via an HTTP CONNECT handshake through the proxy
// (never dialing the target directly). Returns false on any error (fail-closed).
func probeChannelProxy(ch ChannelConfig) bool {
	if ch.RequireProxy == "" {
		return true
	}
	if ch.ProxyLeaseFile != "" && !leaseFileAlive(ch.ProxyLeaseFile) {
		return false
	}
	u, err := url.Parse(ch.RequireProxy)
	if err != nil || u.Host == "" {
		return false
	}
	target := strings.TrimSpace(ch.ProxyProbeHost)
	if target == "" {
		target = defaultProxyProbeHost
	}
	conn, err := net.DialTimeout("tcp", u.Host, 2*time.Second)
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	req := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	if _, err := conn.Write([]byte(req)); err != nil {
		return false
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return false
	}
	fields := strings.Fields(line)
	return len(fields) >= 2 && strings.HasPrefix(fields[0], "HTTP/") && fields[1] == "200"
}

func (r *channelRouter) currentTime() time.Time {
	if r != nil && r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *channelRouter) cooldownPath(poolKey string) string {
	if r == nil || r.home == "" {
		return ""
	}
	return filepath.Join(r.home, "state", "cooldowns", poolKey+".until")
}

func (r *channelRouter) cooldownUntilLocked(poolKey string, now time.Time) time.Time {
	until := r.cooldowns[poolKey]
	if p := r.cooldownPath(poolKey); p != "" {
		if b, err := os.ReadFile(p); err == nil {
			if sec, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil {
				diskUntil := time.Unix(sec, 0)
				if diskUntil.After(until) {
					until = diskUntil
					r.cooldowns[poolKey] = until
				}
			}
		}
	}
	if !until.After(now) {
		delete(r.cooldowns, poolKey)
		return time.Time{}
	}
	return until
}

func (r *channelRouter) markCooldown(provName string, ch ChannelConfig) {
	if r == nil || ch.CooldownSec <= 0 {
		return
	}
	poolKey := ch.poolKey(provName)
	until := r.currentTime().Add(time.Duration(ch.CooldownSec) * time.Second)
	r.mu.Lock()
	if until.After(r.cooldowns[poolKey]) {
		r.cooldowns[poolKey] = until
	}
	r.mu.Unlock()
	if p := r.cooldownPath(poolKey); p != "" {
		if err := os.MkdirAll(filepath.Dir(p), 0700); err == nil {
			_ = os.WriteFile(p, []byte(strconv.FormatInt(until.Unix(), 10)+"\n"), 0600)
		}
	}
}

func (r *channelRouter) stickyChannel(threadID string) string {
	if r == nil || threadID == "" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sticky[threadID]
}

func (r *channelRouter) rememberSticky(threadID, chName string) {
	if r == nil || threadID == "" || chName == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.sticky) > 2048 {
		clear(r.sticky)
	}
	r.sticky[threadID] = chName
}

// orderedCandidates returns enabled channels in selection order:
//  1. Healthy (non-cooling) channels in array order, with stickyChannel
//     promoted to first when healthy (preserving prompt cache on resume).
//  2. Only if every enabled channel is currently cooling, fall back to cooling
//     channels ordered by soonest cooldown expiry so jobs never deadlock.
func (r *channelRouter) orderedCandidates(provName string, prov ProviderConfig, stickyName string) []ChannelConfig {
	active := prov.activeChannels()
	if len(active) == 0 {
		return nil
	}
	now := r.currentTime()
	r.mu.Lock()
	var ready []ChannelConfig
	type coolItem struct {
		ch    ChannelConfig
		until time.Time
	}
	var cooling []coolItem
	for _, ch := range active {
		until := r.cooldownUntilLocked(ch.poolKey(provName), now)
		if until.IsZero() {
			ready = append(ready, ch)
		} else {
			cooling = append(cooling, coolItem{ch: ch, until: until})
		}
	}
	r.mu.Unlock()

	if len(ready) > 0 {
		if stickyName != "" {
			for i, ch := range ready {
				if ch.Name == stickyName && i > 0 {
					copy(ready[1:i+1], ready[0:i])
					ready[0] = ch
					break
				}
			}
		}
		return ready
	}
	sort.SliceStable(cooling, func(i, j int) bool {
		return cooling[i].until.Before(cooling[j].until)
	})
	out := make([]ChannelConfig, 0, len(cooling))
	for _, item := range cooling {
		out = append(out, item.ch)
	}
	return out
}

func (r *channelRouter) reserve(provName string, prov ProviderConfig, stickyName string, exclude map[string]bool) (*os.File, ChannelConfig, error) {
	candidates := r.orderedCandidates(provName, prov, stickyName)
	var tried int
	var lastErr error
	for _, ch := range candidates {
		if exclude[ch.Name] {
			continue
		}
		if !r.proxyReady(ch) {
			continue
		}
		tried++
		f, err := session.Reserve(r.home, ch.poolKey(provName), ch.MaxConcurrency)
		if err == nil {
			return f, ch, nil
		}
		if errors.Is(err, session.ErrBusy) {
			lastErr = jobs.ErrSlotBusy
			continue
		}
		return nil, ChannelConfig{}, err
	}
	if errors.Is(lastErr, jobs.ErrSlotBusy) {
		return nil, ChannelConfig{}, jobs.ErrSlotBusy
	}
	if tried == 0 {
		return nil, ChannelConfig{}, fmt.Errorf("no available channel for provider %s (proxy tunnel down or all channels excluded)", provName)
	}
	return nil, ChannelConfig{}, fmt.Errorf("no available channel for provider %s", provName)
}

func resolveChannelEnv(ch ChannelConfig) (map[string]string, error) {
	var merged map[string]string
	if ch.SettingsFile != "" {
		b, err := os.ReadFile(ch.SettingsFile)
		if err != nil {
			return nil, fmt.Errorf("read channel %s settings_file: %w", ch.Name, err)
		}
		var raw struct {
			Env map[string]string `json:"env"`
		}
		if err := json.Unmarshal(b, &raw); err != nil {
			return nil, fmt.Errorf("parse channel %s settings_file: %w", ch.Name, err)
		}
		if len(raw.Env) > 0 {
			merged = make(map[string]string, len(raw.Env)+len(ch.Env))
			for k, v := range raw.Env {
				merged[k] = v
			}
		}
	}
	if len(ch.Env) > 0 {
		if merged == nil {
			merged = make(map[string]string, len(ch.Env))
		}
		for k, v := range ch.Env {
			merged[k] = v
		}
	}
	return merged, nil
}

func applyChannelToSpec(spec worker.RunSpec, ch ChannelConfig) (worker.RunSpec, error) {
	env, err := resolveChannelEnv(ch)
	if err != nil {
		return spec, err
	}
	if ch.Model != "" {
		spec.Model = ch.Model
	}
	if ch.Effort != "" {
		spec.Effort = ch.Effort
	}
	if len(env) > 0 || ch.RequireProxy != "" {
		copied := make(map[string]string, len(spec.Env)+len(env)+10)
		for k, v := range spec.Env {
			copied[k] = v
		}
		for k, v := range env {
			copied[k] = v
		}
		if ch.RequireProxy != "" {
			copied["HTTP_PROXY"] = ch.RequireProxy
			copied["HTTPS_PROXY"] = ch.RequireProxy
			copied["ALL_PROXY"] = ch.RequireProxy
			copied["http_proxy"] = ch.RequireProxy
			copied["https_proxy"] = ch.RequireProxy
			copied["all_proxy"] = ch.RequireProxy
			copied["NO_PROXY"] = "127.0.0.1,localhost,::1"
			copied["no_proxy"] = "127.0.0.1,localhost,::1"
			if _, ok := copied["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"]; !ok {
				copied["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] = "1"
			}
		}
		spec.Env = copied
	}
	if len(ch.UnsetEnv) > 0 {
		unset := make([]string, 0, len(spec.UnsetEnv)+len(ch.UnsetEnv))
		unset = append(unset, spec.UnsetEnv...)
		unset = append(unset, ch.UnsetEnv...)
		spec.UnsetEnv = unset
	}
	return spec, nil
}

var rateLimitSignals = []string{
	"429",
	"rate_limit",
	"rate limit",
	"too many requests",
	"overloaded_error",
	"overloaded",
	"usage limit",
	"quota exceeded",
	"limit reached",
	"hit your limit",
	"insufficient_quota",
	"credit balance is too low",
}

// upstreamDownSignals mark a channel whose upstream is unavailable. The CLI has
// already spent its own retry budget (codex: channelAttempts) before exiting,
// so the channel cools down and the run moves to the next pool.
var upstreamDownSignals = []string{
	"502 bad gateway",
	"503 service unavailable",
	"504 gateway timeout",
	"service temporarily unavailable",
	"upstream service temporarily unavailable",
	"upstream_error",
}

var proxyFailureSignals = []string{
	"econnrefused",
	"econnreset",
	"proxy",
	"tunnel",
	"socket hang up",
	"connection refused",
}

func readFailureHaystack(res worker.RunResult, stderrPath string) string {
	var haystack strings.Builder
	if res.Failure != "" {
		haystack.WriteString(res.Failure)
		haystack.WriteByte('\n')
	}
	if stderrPath != "" {
		if b, err := os.ReadFile(stderrPath); err == nil {
			if len(b) > 4096 {
				b = b[len(b)-4096:]
			}
			haystack.Write(b)
		}
	}
	return strings.ToLower(haystack.String())
}

func isRateLimitFailure(res worker.RunResult, stderrPath string) bool {
	return hasFailureSignal(res, stderrPath, rateLimitSignals)
}

// isChannelExhausted reports a failure that no retry on the same channel will
// fix: rate limiting or an unavailable upstream.
func isChannelExhausted(res worker.RunResult, stderrPath string) bool {
	return hasFailureSignal(res, stderrPath, rateLimitSignals) || hasFailureSignal(res, stderrPath, upstreamDownSignals)
}

func hasFailureSignal(res worker.RunResult, stderrPath string, signals []string) bool {
	if res.ExitCode == 0 {
		return false
	}
	lower := readFailureHaystack(res, stderrPath)
	for _, sig := range signals {
		if strings.Contains(lower, sig) {
			return true
		}
	}
	return false
}

func isProxyFailure(res worker.RunResult, stderrPath string) bool {
	if res.ExitCode == 0 {
		return false
	}
	lower := readFailureHaystack(res, stderrPath)
	for _, sig := range proxyFailureSignals {
		if strings.Contains(lower, sig) {
			return true
		}
	}
	return false
}

type channelChoice struct {
	mu sync.Mutex
	ch ChannelConfig
	ok bool
}

func (c *channelChoice) set(ch ChannelConfig) {
	c.mu.Lock()
	c.ch = ch
	c.ok = true
	c.mu.Unlock()
}

func (c *channelChoice) get() (ChannelConfig, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ch, c.ok
}

type channelRunner struct {
	base     worker.Runner
	router   *channelRouter
	provName string
	provCfg  ProviderConfig
	choice   *channelChoice
}

func (r *channelRunner) Run(ctx context.Context, spec worker.RunSpec, hooks worker.Hooks) (worker.RunResult, error) {
	ch, ok := r.choice.get()
	if !ok {
		active := r.provCfg.activeChannels()
		if len(active) == 0 {
			return r.base.Run(ctx, spec, hooks)
		}
		ch = active[0]
	}

	tried := map[string]bool{}
	var extraSlots []*os.File
	defer func() {
		for _, f := range extraSlots {
			_ = f.Close()
		}
	}()

	for {
		tried[ch.Name] = true
		if !r.router.proxyReady(ch) {
			if len(tried) >= len(r.provCfg.activeChannels()) {
				return worker.RunResult{ExitCode: 1, Failure: "required proxy tunnel unavailable"}, nil
			}
			slot, nextCh, err := r.router.reserve(r.provName, r.provCfg, "", tried)
			if err != nil {
				return worker.RunResult{ExitCode: 1, Failure: "required proxy tunnel unavailable"}, nil
			}
			extraSlots = append(extraSlots, slot)
			ch = nextCh
			continue
		}
		runSpec, err := applyChannelToSpec(spec, ch)
		if err != nil {
			return worker.RunResult{}, err
		}
		res, runErr := r.base.Run(ctx, runSpec, hooks)
		if runErr == nil && res.ExitCode == 0 {
			r.router.rememberSticky(res.ThreadID, ch.Name)
			return res, nil
		}
		proxyDrop := ch.RequireProxy != "" && (isProxyFailure(res, spec.StderrPath) || !r.router.proxyReady(ch))
		exhausted := isChannelExhausted(res, spec.StderrPath)
		if ctx.Err() != nil || (!exhausted && !proxyDrop) {
			if res.ThreadID != "" {
				r.router.rememberSticky(res.ThreadID, ch.Name)
			}
			return res, runErr
		}
		if exhausted {
			r.router.markCooldown(r.provName, ch)
		}
		if len(tried) >= len(r.provCfg.activeChannels()) {
			return res, runErr
		}
		slot, nextCh, err := r.router.reserve(r.provName, r.provCfg, "", tried)
		if err != nil {
			return res, runErr
		}
		extraSlots = append(extraSlots, slot)
		ch = nextCh
	}
}

// channelDoctorEndpoint returns a redacted endpoint label safe for doctor output.
func channelDoctorEndpoint(ch ChannelConfig) string {
	env, err := resolveChannelEnv(ch)
	if err != nil {
		return "error"
	}
	for _, k := range []string{"ANTHROPIC_BASE_URL", "OPENAI_BASE_URL"} {
		if raw := strings.TrimSpace(env[k]); raw != "" {
			if u, err := url.Parse(raw); err == nil && u.Host != "" {
				return u.Host
			}
			return "custom"
		}
	}
	return "direct"
}
