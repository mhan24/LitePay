// Package notify sends optional operational alerts to Telegram.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"litepay/internal/config"
)

const DefaultTelegramAPIBase = "https://api.telegram.org"

type Telegram struct {
	client   *http.Client
	mu       sync.Mutex
	lastSent map[string]time.Time
}

func NewTelegram() *Telegram {
	return &Telegram{
		client: &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		lastSent: make(map[string]time.Time),
	}
}

func ValidateAPIBase(raw string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	if base == "" {
		return DefaultTelegramAPIBase, nil
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return "", fmt.Errorf("Telegram API 地址须为合法的 http:// 或 https:// 地址")
	}
	return base, nil
}

// SendAlert delivers an alert asynchronously with per-key cooldown deduplication.
func (t *Telegram) SendAlert(cfg *config.Config, key string, cooldown time.Duration, text string) {
	if t == nil || cfg == nil || !cfg.Notify.TelegramEnabled {
		return
	}
	token := strings.TrimSpace(cfg.Notify.TelegramBotToken)
	chatID := strings.TrimSpace(cfg.Notify.TelegramChatID)
	if token == "" || chatID == "" {
		return
	}
	now := time.Now()
	if key != "" && cooldown > 0 {
		t.mu.Lock()
		if prev, ok := t.lastSent[key]; ok && now.Sub(prev) < cooldown {
			t.mu.Unlock()
			return
		}
		if len(t.lastSent) > 256 {
			clear(t.lastSent)
		}
		t.lastSent[key] = now
		t.mu.Unlock()
	}
	apiBase := cfg.Notify.TelegramAPIBase
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := t.Send(ctx, apiBase, token, chatID, text); err != nil {
			slog.Warn("Telegram 告警发送失败", "key", key, "err", err)
		}
	}()
}

// Send performs a synchronous Telegram sendMessage API call.
func (t *Telegram) Send(ctx context.Context, apiBase, token, chatID, text string) error {
	base, err := ValidateAPIBase(apiBase)
	if err != nil {
		return err
	}
	token = strings.TrimSpace(token)
	chatID = strings.TrimSpace(chatID)
	if token == "" || chatID == "" {
		return fmt.Errorf("请先填写 Telegram Bot Token 和 Chat ID")
	}
	body, err := json.Marshal(map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"disable_web_page_preview": true,
	})
	if err != nil {
		return err
	}
	endpoint := base + "/bot" + url.PathEscape(token) + "/sendMessage"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Telegram 返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var res struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(raw, &res); err == nil && !res.OK {
		return fmt.Errorf("Telegram 拒绝请求: %s", res.Description)
	}
	return nil
}
