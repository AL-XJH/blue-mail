package main

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	smtpserver "github.com/emersion/go-smtp"
	"golang.org/x/net/netutil"

	"blue-mail-api/internal/app"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg := app.LoadConfig()

	svc, err := app.New(cfg, logger)
	if err != nil {
		logger.Error("failed to initialize app", "error", err)
		os.Exit(1)
	}
	defer svc.Close()

	server := &http.Server{
		Addr:              cfg.Addr,
		Handler:           svc.Router(),
		ReadHeaderTimeout: 10 * time.Second,
		// 请求体最大 64MB（写信附件走 JSON base64），读超时要覆盖慢速移动网络的
		// 上传耗时，同时给慢速请求体一个上界，不能让它无限占住连接。
		ReadTimeout: 30 * time.Minute,
		// 附件下载等普通响应的写超时；SSE 在 handler 内会单独清除本连接的写截止时间。
		WriteTimeout: 30 * time.Minute,
		IdleTimeout:  2 * time.Minute,
	}
	server.RegisterOnShutdown(svc.StopEventStreams)
	submissionServers := &app.SubmissionServers{}
	var submissionTLSConfig *tls.Config
	if strings.TrimSpace(cfg.SubmissionAddr) != "" || strings.TrimSpace(cfg.SubmissionTLSAddr) != "" {
		tlsConfig, err := app.LoadServerTLSConfig(cfg)
		if err != nil {
			logger.Error("failed to initialize TLS config", "error", err)
			os.Exit(1)
		}
		submissionTLSConfig = tlsConfig
		submissionServers = svc.NewSubmissionServers(tlsConfig)
	}

	go func() {
		logger.Info(app.ProductName+" API listening", "addr", cfg.Addr)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server stopped unexpectedly", "error", err)
			os.Exit(1)
		}
	}()
	// 提交端口是公网可连的：不限连接数时，每个连接都占一个 goroutine + 45s，
	// 洪泛能把 webmail/IMAP/worker 一起饿死。
	// LimitListener 并不拒绝超额连接，只是暂停 Accept：多出来的连接留在内核
	// backlog 里排队，客户端表现为连上后迟迟收不到 SMTP 问候，而不是被拒绝。
	const submissionConnectionLimit = 200
	if submissionServers.Plain != nil {
		listener, err := net.Listen("tcp", cfg.SubmissionAddr)
		if err != nil {
			logger.Error("failed to listen for SMTP submission", "error", err)
			os.Exit(1)
		}
		listener = netutil.LimitListener(listener, submissionConnectionLimit)
		go func() {
			logger.Info(app.ProductName+" SMTP submission listening", "addr", cfg.SubmissionAddr)
			if err := submissionServers.Plain.Serve(listener); err != nil && !errors.Is(err, smtpserver.ErrServerClosed) {
				logger.Error("smtp submission server stopped unexpectedly", "error", err)
				os.Exit(1)
			}
		}()
	}
	if submissionServers.TLS != nil {
		listener, err := net.Listen("tcp", cfg.SubmissionTLSAddr)
		if err != nil {
			logger.Error("failed to listen for SMTP submission TLS", "error", err)
			os.Exit(1)
		}
		// LimitListener 的包装会隐藏 *tls.Conn 类型，go-smtp 就认为连接没加密、
		// 拒绝 AUTH（523 TLS is required）。必须先限流再套 TLS。
		listener = tls.NewListener(netutil.LimitListener(listener, submissionConnectionLimit), submissionTLSConfig)
		go func() {
			logger.Info(app.ProductName+" SMTP implicit TLS submission listening", "addr", cfg.SubmissionTLSAddr)
			if err := submissionServers.TLS.Serve(listener); err != nil && !errors.Is(err, smtpserver.ErrServerClosed) {
				logger.Error("smtp tls submission server stopped unexpectedly", "error", err)
				os.Exit(1)
			}
		}()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()

	// HTTP 与 SMTP 各自独立的预算并并行关闭：大附件上传可能耗尽 HTTP 的
	// 10s，若共用同一个 ctx 串行执行，SMTP 提交连接会拿到已过期的 ctx 被直接断开。
	httpShutdownCtx, cancelHTTP := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelHTTP()
	submissionShutdownCtx, cancelSubmission := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelSubmission()
	var shutdownWG sync.WaitGroup
	var httpShutdownErr, submissionShutdownErr error
	shutdownWG.Add(2)
	go func() {
		defer shutdownWG.Done()
		httpShutdownErr = server.Shutdown(httpShutdownCtx)
	}()
	go func() {
		defer shutdownWG.Done()
		submissionShutdownErr = submissionServers.Shutdown(submissionShutdownCtx)
	}()
	shutdownWG.Wait()
	if httpShutdownErr != nil {
		logger.Error("server shutdown failed", "error", httpShutdownErr)
		_ = server.Close()
	}
	if submissionShutdownErr != nil {
		logger.Error("smtp submission shutdown failed", "error", submissionShutdownErr)
	}
	if httpShutdownErr != nil || submissionShutdownErr != nil {
		if err := svc.Close(); err != nil {
			logger.Error("app shutdown failed", "error", err)
		}
		os.Exit(1)
	}
	logger.Info("server stopped")
}
