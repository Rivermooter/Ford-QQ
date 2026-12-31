package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/Rivermooter/Rune/adapter"
	r "github.com/Rivermooter/Rune/runeproto"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type payload struct {
	Op    int             `json:"op"`
	Event string          `json:"t"`
	Seq   *int64          `json:"s"`
	Data  json.RawMessage `json:"d"`
}

func (p payload) message(account string) (r.Message, bool) {
	var d struct {
		ID        string    `json:"id"`
		Content   string    `json:"content"`
		Group     string    `json:"group_openid"`
		Timestamp time.Time `json:"timestamp"`
		Author    struct {
			User   string `json:"user_openid"`
			Member string `json:"member_openid"`
		} `json:"author"`
	}
	var m r.Message
	if json.Unmarshal(p.Data, &d) != nil || d.ID == "" || strings.TrimSpace(d.Content) == "" {
		return m, false
	}
	if d.Timestamp.IsZero() {
		d.Timestamp = time.Now()
	}
	m = r.Message{Type: r.TypeMessageCreated, Platform: "qq", Account: account, MessageID: d.ID,
		Time: d.Timestamp.UnixMilli(), Text: d.Content, Parts: []r.Part{{Type: r.PartText, Text: d.Content}}}
	switch p.Event {
	case "C2C_MESSAGE_CREATE":
		m.ChatType, m.ChatID, m.SenderID = r.ChatPrivate, d.Author.User, d.Author.User
	case "GROUP_AT_MESSAGE_CREATE":
		// QQ 已从 content 中移除 @机器人 的前缀。
		m.ChatType, m.ChatID, m.SenderID = r.ChatGroup, d.Group, d.Author.Member
		m.MentionedMe = true
		m.Mentions = []string{account}
	default:
		return m, false
	}
	return m, m.ChatID != "" && m.SenderID != ""
}

type session struct {
	id  string
	seq *int64
}

func (b *qqBot) listen(ctx context.Context, ford *adapter.Client) error {
	var s session
	delay := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := b.connect(ctx, ford, &s)
		if ctx.Err() != nil {
			break
		}
		if time.Since(start) > time.Minute {
			delay = time.Second
		}
		slog.Warn("QQ 网关断开，稍后重连", "err", err, "wait", delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay = min(delay*2, 30*time.Second)
	}
	return ctx.Err()
}

func (b *qqBot) connect(ctx context.Context, ford *adapter.Client, s *session) error {
	token, err := b.access(ctx)
	if err != nil {
		return err
	}
	var gateway struct {
		URL string `json:"url"`
	}
	if err := b.request(ctx, "/gateway", token, nil, &gateway); err != nil {
		return err
	}
	if !strings.HasPrefix(gateway.URL, "wss://") {
		return errors.New("QQ 网关地址必须为 wss")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	start, stop := context.WithTimeout(ctx, 20*time.Second)
	defer stop()
	client := *b.http
	client.Timeout = 0
	ws, _, err := websocket.Dial(start, gateway.URL, &websocket.DialOptions{HTTPClient: &client})
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	ws.SetReadLimit(2 << 20)
	var hello payload
	if err := wsjson.Read(start, ws, &hello); err != nil {
		return err
	}
	var h struct {
		Interval int `json:"heartbeat_interval"`
	}
	if hello.Op != 10 || json.Unmarshal(hello.Data, &h) != nil || h.Interval <= 0 || h.Interval > 300000 {
		return errors.New("无效的 QQ Hello")
	}
	auth := map[string]any{"op": 2, "d": map[string]any{"token": token, "intents": 1 << 25, "shard": []int{0, 1}}}
	if s.id != "" && s.seq != nil {
		auth = map[string]any{"op": 6, "d": map[string]any{"token": token, "session_id": s.id, "seq": s.seq}}
	}
	if err := wsjson.Write(start, ws, auth); err != nil {
		return err
	}
	stop()

	in := make(chan payload)
	fail := make(chan error, 1)
	go func() {
		for {
			var p payload
			if err := wsjson.Read(ctx, ws, &p); err != nil {
				fail <- err
				return
			}
			select {
			case in <- p:
			case <-ctx.Done():
				return
			}
		}
	}()
	interval := time.Duration(h.Interval) * time.Millisecond
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	ack := true
	ready := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-fail:
			switch websocket.CloseStatus(err) {
			case 4007, 4009:
				*s = session{}
			}
			return err
		case <-ticker.C:
			if !ack || !ready {
				return errors.New("QQ 登录或心跳超时")
			}
			ack = false
			write, done := context.WithTimeout(ctx, 10*time.Second)
			err := wsjson.Write(write, ws, map[string]any{"op": 1, "d": s.seq})
			done()
			if err != nil {
				return err
			}
		case p := <-in:
			switch p.Op {
			case 7:
				return errors.New("QQ 要求重连")
			case 9:
				*s = session{}
				return errors.New("QQ 会话失效")
			case 11:
				ack = true
			case 0:
				switch p.Event {
				case "READY":
					var d struct {
						ID string `json:"session_id"`
					}
					if json.Unmarshal(p.Data, &d) != nil || d.ID == "" {
						return errors.New("QQ 未返回会话 ID")
					}
					s.id = d.ID
					ready = true
					slog.Info("QQ 官方机器人已连接", "account", b.account)
				case "RESUMED":
					ready = true
				case "C2C_MESSAGE_CREATE", "GROUP_AT_MESSAGE_CREATE":
					if m, ok := p.message(b.account); ok {
						push, done := context.WithTimeout(ctx, min(interval/2, 15*time.Second))
						_, err := ford.Push(push, m)
						done()
						if err != nil {
							return err
						}
					}
				}
				// 只恢复到 Ford 已确认的位置，未确认的事件交给网关重放。
				if p.Seq != nil {
					s.seq = p.Seq
				}
			}
		}
	}
}
