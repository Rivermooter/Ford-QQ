package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	r "github.com/Rivermooter/Rune/runeproto"
)

type qqBot struct {
	account, appID, secret string
	base                   string
	http                   *http.Client
	mu                     sync.Mutex
	token                  string
	refresh                time.Time
	seq                    atomic.Uint32
}

func (b *qqBot) access(ctx context.Context) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if time.Now().Before(b.refresh) {
		return b.token, nil
	}
	var result struct {
		Token   string      `json:"access_token"`
		Expires json.Number `json:"expires_in"`
	}
	body := map[string]string{"appId": b.appID, "clientSecret": b.secret}
	if err := b.request(ctx, "/app/getAppAccessToken", "", body, &result); err != nil {
		return "", err
	}
	seconds, err := strconv.Atoi(result.Expires.String())
	if err != nil || seconds <= 0 || result.Token == "" {
		return "", errors.New("QQ 没有返回有效的 access_token 或 expires_in")
	}
	b.token = "QQBot " + result.Token
	b.refresh = time.Now().Add(time.Duration(seconds-min(45, seconds/2)) * time.Second)
	return b.token, nil
}

func (b *qqBot) request(ctx context.Context, path, token string, body, result any) error {
	method := http.MethodGet
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return err
		}
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, b.base+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", token)
		req.Header.Set("X-Union-Appid", b.appID)
	}
	resp, err := b.http.Do(req)
	if err != nil {
		return fmt.Errorf("QQ API 请求失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		return r.Errorf(r.CodeRateLimited, "QQ API 限流")
	}
	if resp.StatusCode >= 500 {
		return r.Errorf(r.CodeOffline, "QQ API 暂不可用: HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode/100 != 2 {
		if resp.StatusCode == http.StatusUnauthorized && token != "" {
			b.mu.Lock()
			if token == b.token {
				b.refresh = time.Time{}
			}
			b.mu.Unlock()
		}
		return r.Errorf(r.CodeRejected, "QQ API 拒绝请求: HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(result)
}

func (b *qqBot) Send(ctx context.Context, p r.SendMessageParams) (string, error) {
	if p.Account != b.account || p.Platform != "qq" {
		return "", r.Errorf(r.CodeForbidden, "QQ 账号不匹配")
	}
	if p.ChatID == "" || p.ChatID == "." || p.ChatID == ".." {
		return "", r.Errorf(r.CodeBadParams, "缺少有效的 OpenID")
	}
	var target string
	switch p.ChatType {
	case r.ChatGroup:
		target = "groups"
	case r.ChatPrivate:
		target = "users"
	default:
		return "", r.Errorf(r.CodeUnsupported, "只支持 QQ 群聊和私聊")
	}
	var text strings.Builder
	for _, part := range p.Parts {
		if part.Type != r.PartText {
			return "", r.Errorf(r.CodeUnsupported, "只支持纯文字消息")
		}
		text.WriteString(part.Text)
	}
	if strings.TrimSpace(text.String()) == "" {
		return "", r.Errorf(r.CodeBadParams, "消息不能为空")
	}
	body := map[string]any{"msg_type": 0, "content": text.String()}
	if p.ReplyToMessageID != "" {
		body["msg_id"] = p.ReplyToMessageID
		body["msg_seq"] = b.seq.Add(1)
	}
	token, err := b.access(ctx)
	if err != nil {
		return "", err
	}
	var result struct {
		ID string `json:"id"`
	}
	path := "/v2/" + target + "/" + url.PathEscape(p.ChatID) + "/messages"
	if err := b.request(ctx, path, token, body, &result); err != nil {
		return "", err
	}
	if result.ID == "" {
		return "", r.Errorf(r.CodeRejected, "QQ 没有返回消息 ID")
	}
	return result.ID, nil
}
