package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rivermooter/Rune/adapter"
	r "github.com/Rivermooter/Rune/runeproto"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestOfficialRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var tokens, connections atomic.Int32
	mux := http.NewServeMux()
	server := httptest.NewTLSServer(mux)
	defer server.Close()
	mux.HandleFunc("POST /app/getAppAccessToken", func(w http.ResponseWriter, req *http.Request) {
		var in map[string]string
		if json.NewDecoder(req.Body).Decode(&in) != nil || in["appId"] != "app" || in["clientSecret"] != "sample" {
			t.Error("凭证请求格式不对")
		}
		tokens.Add(1)
		fmt.Fprint(w, `{"access_token":"sample-access","expires_in":"7200"}`)
	})
	mux.HandleFunc("GET /gateway", func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "QQBot sample-access" {
			t.Error("网关请求鉴权失败")
		}
		fmt.Fprintf(w, `{"url":"%s/ws"}`, "wss"+strings.TrimPrefix(server.URL, "https"))
	})
	replies := make(chan string, 2)
	mux.HandleFunc("POST /v2/", func(w http.ResponseWriter, req *http.Request) {
		var body map[string]any
		if req.Header.Get("Authorization") != "QQBot sample-access" || json.NewDecoder(req.Body).Decode(&body) != nil ||
			body["content"] != "收到" || body["msg_type"] != float64(0) || body["msg_seq"] == nil {
			t.Error("文字回复格式或鉴权不对")
		}
		replies <- fmt.Sprintf("%s:%v", req.URL.Path, body["msg_id"])
		fmt.Fprint(w, `{"id":"sent"}`)
	})
	heartbeat := make(chan struct{}, 1)
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, req *http.Request) {
		ws, err := websocket.Accept(w, req, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer ws.CloseNow()
		write := func(data string) {
			if err := ws.Write(ctx, websocket.MessageText, []byte(data)); err != nil {
				t.Error(err)
			}
		}
		write(`{"op":10,"d":{"heartbeat_interval":1000}}`)
		var auth payload
		var d map[string]any
		if wsjson.Read(ctx, ws, &auth) != nil || json.Unmarshal(auth.Data, &d) != nil || d["token"] != "QQBot sample-access" {
			t.Error("网关鉴权帧格式不对")
			return
		}
		switch connections.Add(1) {
		case 1:
			if auth.Op != 2 || d["intents"] != float64(1<<25) {
				t.Error("订阅事件类型不对")
			}
			write(`{"op":0,"t":"READY","s":1,"d":{"session_id":"sid"}}`)
			write(`{"op":0,"t":"GROUP_AT_MESSAGE_CREATE","s":2,"d":{"id":"g1","group_openid":"group","author":{"member_openid":"member"},"content":"你好","timestamp":"2026-01-01T08:00:00+08:00"}}`)
			write(`{"op":7}`)
		case 2:
			if auth.Op != 6 || d["session_id"] != "sid" || d["seq"] != float64(2) {
				t.Error("恢复时没有使用上次确认的序号")
			}
			write(`{"op":0,"t":"RESUMED","s":3,"d":""}`)
			write(`{"op":0,"t":"C2C_MESSAGE_CREATE","s":4,"d":{"id":"p1","author":{"user_openid":"user"},"content":"你好"}}`)
			var ping payload
			if wsjson.Read(ctx, ws, &ping) != nil || ping.Op != 1 || string(ping.Data) != "4" {
				t.Error("心跳序号不对")
				return
			}
			write(`{"op":11}`)
			heartbeat <- struct{}{}
			<-ctx.Done()
		default:
			t.Error("意外的重连")
		}
	})

	sockets := make(chan *websocket.Conn, 1)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ws, err := websocket.Accept(w, req, nil)
		if err != nil {
			t.Error(err)
			return
		}
		sockets <- ws
	}))
	defer hub.Close()
	bot := &qqBot{base: server.URL, http: server.Client(), account: "main", appID: "app", secret: "sample"}
	ford := &adapter.Client{URL: "ws" + strings.TrimPrefix(hub.URL, "http") + "/v1/adapter", Token: "test-ford", Platform: "qq", Accounts: []string{"main"}, Sender: bot}
	done := make(chan error, 1)
	go func() { done <- serve(ctx, bot, ford) }()
	defer func() { cancel(); <-done }()
	var ws *websocket.Conn
	select {
	case ws = <-sockets:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer ws.CloseNow()
	read := func() r.Frame {
		var f r.Frame
		if err := wsjson.Read(ctx, ws, &f); err != nil {
			t.Fatal(err)
		}
		return f
	}
	write := func(f r.Frame) {
		if err := wsjson.Write(ctx, ws, f); err != nil {
			t.Fatal(err)
		}
	}
	if f := read(); f.Op != r.OpHello || f.Platform != "qq" || f.Token != "test-ford" || len(f.Accounts) != 1 || f.Accounts[0] != "main" {
		t.Fatal("Ford hello 不对")
	}
	write(r.Frame{Op: r.OpReady, Platform: "qq", Accounts: []string{"main"}})
	for _, want := range []struct{ kind, chat, user, id, target string }{
		{"group", "group", "member", "g1", "/v2/groups/group/messages:g1"},
		{"private", "user", "user", "p1", "/v2/users/user/messages:p1"},
	} {
		f := read()
		var m r.Message
		if f.Op != r.OpEvent || json.Unmarshal(f.Data, &m) != nil || m.Account != "main" || m.Platform != "qq" || m.ChatType != want.kind || m.SenderID != want.user ||
			m.ChatID != want.chat || m.MessageID != want.id || m.Text != "你好" || m.MentionedMe != (want.kind == "group") {
			t.Fatalf("Rune 消息不对: %+v", m)
		}
		write(r.ResultFrame(f.Echo, r.IngestResult{}, nil))
		action, err := r.ActionFrame("send-"+want.id, r.ActionSendMessage, r.SendMessageParams{
			Account: "main", Platform: "qq", ChatType: m.ChatType, ChatID: m.ChatID, ReplyToMessageID: m.MessageID,
			Parts: []r.Part{{Type: r.PartText, Text: "收到"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		write(action)
		result := read()
		if !result.OK || result.Echo != action.Echo || !strings.Contains(string(result.Data), `"message_id":"sent"`) {
			t.Fatalf("发送失败: %+v", result)
		}
		select {
		case got := <-replies:
			if got != want.target {
				t.Fatalf("回复地址错误: %s", got)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	select {
	case <-heartbeat:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if tokens.Load() != 1 {
		t.Fatal("没有复用 access_token")
	}
}

func TestRejectInvalidMessages(t *testing.T) {
	b := &qqBot{account: "main"}
	p := r.SendMessageParams{Platform: "qq", Account: "other", ChatType: r.ChatGroup, ChatID: "group", Parts: []r.Part{{Type: r.PartImage}}}
	if _, err := b.Send(t.Context(), p); err == nil || r.AsError(err).Code != r.CodeForbidden {
		t.Fatal("允许了跨账号发送")
	}
	p.Account = "main"
	if _, err := b.Send(t.Context(), p); err == nil || r.AsError(err).Code != r.CodeUnsupported {
		t.Fatal("不应发送图片")
	}
	for _, data := range []string{`{}`, `{"id":"id","content":"text","author":{"member_openid":"member"}}`, `{"id":"id","group_openid":"g","author":{"member_openid":"member"}}`} {
		if _, ok := (payload{Event: "GROUP_AT_MESSAGE_CREATE", Data: json.RawMessage(data)}).message("main"); ok {
			t.Error("不应推送缺字段消息")
		}
	}
}

func TestExampleRequiresCredentials(t *testing.T) {
	t.Setenv("QQ_ADAPTER_TOKEN", "test-ford")
	t.Setenv("QQ_APP_ID", "test-app")
	t.Setenv("QQ_APP_SECRET", "")
	if err := run(t.Context(), "../../examples/ford-qq.yaml"); err == nil || !strings.Contains(err.Error(), "QQ_APP_SECRET") {
		t.Fatalf("示例配置未校验凭证: %v", err)
	}
}
