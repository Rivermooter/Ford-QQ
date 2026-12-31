package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Rivermooter/Rune/adapter"
	"gopkg.in/yaml.v3"
)

type config struct {
	Account string `yaml:"account"`
	Ford    struct {
		URL      string `yaml:"url"`
		TokenEnv string `yaml:"token_env"`
	} `yaml:"ford"`
	QQ struct {
		AppIDEnv  string `yaml:"app_id_env"`
		SecretEnv string `yaml:"app_secret_env"`
	} `yaml:"qq"`
}

func main() {
	path := flag.String("config", "ford-qq.yaml", "配置文件")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *path); err != nil && ctx.Err() == nil {
		slog.Error("ford-qq 退出", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var cfg config
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return err
	}
	if cfg.Account == "" || cfg.Ford.URL == "" {
		return errors.New("请填写 account 和 ford.url")
	}
	env := func(key string) string { return strings.TrimSpace(os.Getenv(key)) }
	for _, key := range []string{cfg.Ford.TokenEnv, cfg.QQ.AppIDEnv, cfg.QQ.SecretEnv} {
		if key == "" || env(key) == "" {
			return fmt.Errorf("未配置环境变量 %q，请检查 ford.token_env、qq.app_id_env 和 qq.app_secret_env", key)
		}
	}

	bot := &qqBot{account: cfg.Account, appID: env(cfg.QQ.AppIDEnv), secret: env(cfg.QQ.SecretEnv),
		base: "https://api.bot.qq.com", http: &http.Client{Timeout: 15 * time.Second}}
	ford := &adapter.Client{URL: cfg.Ford.URL, Token: env(cfg.Ford.TokenEnv),
		Platform: "qq", Accounts: []string{cfg.Account}, Sender: bot}
	return serve(ctx, bot, ford)
}

func serve(ctx context.Context, bot *qqBot, ford *adapter.Client) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 2)
	go func() { done <- ford.Run(ctx) }()
	go func() { done <- bot.listen(ctx, ford) }()
	err := <-done
	cancel()
	<-done
	return err
}
