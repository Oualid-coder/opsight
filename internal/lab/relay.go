// Package lab is the test bench: it drives the observed stack (traffic,
// fault injection), plays a scripted assistant against the MCP server and
// measures the results. It is linked into opsight-lab only, never into the
// MCP server.
package lab

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Relay drives the observed stack the way its own chaos tool does: test
// tenants, the public API and the fake providers' fault endpoint.
type Relay struct {
	APIURL    string
	WorkerURL string
	TokenURL  string
	Getenv    func(string) string // reads TEST_SECRET_TENANT_<NAME>
	Client    *http.Client
}

// NewRelay returns a driver for the local stack on its default ports.
func NewRelay(getenv func(string) string) *Relay {
	return &Relay{ //nolint:gosec // local URLs, no credential
		APIURL:    "http://127.0.0.1:8780",
		WorkerURL: "http://127.0.0.1:8781",
		TokenURL:  "http://127.0.0.1:8740/realms/relay/protocol/openid-connect/token",
		Getenv:    getenv,
		Client:    &http.Client{Timeout: 10 * time.Second},
	}
}

// Tenants are the test clients of the local identity provider.
var Tenants = []string{"alpha", "bravo", "charlie", "delta", "echo"}

// Channels are the delivery channels, in fallback order.
var Channels = []string{"sms", "whatsapp", "email"}

// Token gets an access token for a test tenant (client credentials grant).
func (r *Relay) Token(ctx context.Context, tenant string) (string, error) {
	secret := r.Getenv("TEST_SECRET_TENANT_" + strings.ToUpper(tenant))
	if secret == "" {
		return "", fmt.Errorf("TEST_SECRET_TENANT_%s is not set (run through make)", strings.ToUpper(tenant))
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {"tenant-" + tenant}, "client_secret": {secret}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := r.Client.Do(req)
	if err != nil {
		return "", fmt.Errorf("identity provider unreachable: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil || res.StatusCode != http.StatusOK || out.AccessToken == "" {
		return "", fmt.Errorf("token endpoint answered HTTP %d for tenant-%s", res.StatusCode, tenant)
	}
	return out.AccessToken, nil
}

// Tokens gets one token per test tenant. A token lives five minutes.
func (r *Relay) Tokens(ctx context.Context) ([]string, error) {
	tokens := make([]string, len(Tenants))
	for i, tenant := range Tenants {
		token, err := r.Token(ctx, tenant)
		if err != nil {
			return nil, err
		}
		tokens[i] = token
	}
	return tokens, nil
}

// Send asks for an OTP and returns the HTTP status.
func (r *Relay) Send(ctx context.Context, token, phone string) (int, error) {
	body, _ := json.Marshal(map[string]string{"phone": phone, "channel_preference": "CHANNEL_SMS"})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.APIURL+"/v1/otp/send", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := r.Client.Do(req)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	return res.StatusCode, nil
}

// Faults is the fault configuration of one fake provider.
type Faults struct {
	Down               bool          `json:"down,omitempty"`
	ErrorRate          float64       `json:"error_rate,omitempty"`
	PermanentErrorRate float64       `json:"permanent_error_rate,omitempty"`
	TimeoutRate        float64       `json:"timeout_rate,omitempty"`
	Latency            time.Duration `json:"latency,omitempty"`
}

// SetFaults replaces the faults of one channel's fake provider.
func (r *Relay) SetFaults(ctx context.Context, channel string, f Faults) error {
	body, _ := json.Marshal(f)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, r.WorkerURL+"/admin/faults/"+channel, bytes.NewReader(body))
	if err != nil {
		return err
	}
	res, err := r.Client.Do(req)
	if err != nil {
		return fmt.Errorf("worker unreachable: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("fault endpoint answered HTTP %d", res.StatusCode)
	}
	return nil
}

// Heal removes every injected fault.
func (r *Relay) Heal(ctx context.Context) error {
	var first error
	for _, channel := range Channels {
		if err := r.SetFaults(ctx, channel, Faults{}); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// RandomPhone returns a number under +999, which is not an assigned country
// code: these numbers cannot exist.
func RandomPhone() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000_000))
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("+999%09d", n)
}

// Load sends OTP requests at a steady rate, spread over the tokens, until
// stop is called. phone picks the destination of each request.
type Load struct {
	mu       sync.Mutex
	statuses map[int]int
	cancel   context.CancelFunc
	done     chan struct{}
}

// StartLoad starts sending perSecond requests per second in the background.
func (r *Relay) StartLoad(ctx context.Context, tokens []string, perSecond int, phone func(i int) string) *Load {
	ctx, cancel := context.WithCancel(ctx)
	l := &Load{statuses: map[int]int{}, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(l.done)
		ticker := time.NewTicker(time.Second / time.Duration(perSecond))
		defer ticker.Stop()
		var wg sync.WaitGroup
		defer wg.Wait()
		for i := 0; ; i++ {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				status, err := r.Send(ctx, tokens[i%len(tokens)], phone(i))
				if err != nil {
					status = 0
				}
				l.mu.Lock()
				l.statuses[status]++
				l.mu.Unlock()
			}(i)
		}
	}()
	return l
}

// Stop ends the load and returns how many requests got each HTTP status
// (0 for transport errors).
func (l *Load) Stop() map[int]int {
	l.cancel()
	<-l.done
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.statuses
}

// Docker runs a docker CLI command against a container of the stack. It is
// only used to pause and resume the worker in the "worker stuck" scenario.
func Docker(ctx context.Context, args ...string) error {
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput() //nolint:gosec // fixed commands of the test bench
	if err != nil {
		return fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
