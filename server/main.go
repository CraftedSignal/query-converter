package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"golang.org/x/oauth2/google"
)

func main() {
	if run() != nil {
		log.Print("collector stopped: configuration or service failure")
		os.Exit(1)
	}
}
func run() error {
	project := os.Getenv("GOOGLE_CLOUD_PROJECT")
	siteKey := os.Getenv("BOT_SITE_KEY")
	bucket := os.Getenv("REPORT_BUCKET")
	if bucket != project+"-reports" || !regexp.MustCompile(`^[a-z][a-z0-9-]{4,61}[a-z0-9]$`).MatchString(project) || !regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`).MatchString(siteKey) {
		return errors.New("invalid configuration")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	client, err := google.DefaultClient(ctx, "https://www.googleapis.com/auth/cloud-platform")
	if err != nil {
		return errors.New("credentials unavailable")
	}
	client.Timeout = 5 * time.Second
	h, err := NewHandler(Config{Origins: strings.Split(os.Getenv("ALLOWED_ORIGINS"), ","), ReportHost: os.Getenv("REPORT_HOST"), MinimumScore: .5, MaxPerMinute: 30, MaxCacheEntries: 1024}, EnterpriseVerifier{Client: client, Project: project, SiteKey: siteKey}, CloudLogWriter{Client: client, Project: project, Bucket: bucket})
	if err != nil {
		return err
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	if !regexp.MustCompile(`^[0-9]{2,5}$`).MatchString(port) {
		return errors.New("invalid port")
	}
	server := &http.Server{Addr: ":" + port, Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 12 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 * 1024, ErrorLog: log.New(io.Discard, "", 0)}
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe() }()
	select {
	case err = <-done:
		if err == http.ErrServerClosed {
			return nil
		}
		return errors.New("server unavailable")
	case <-ctx.Done():
		shutdown, c := context.WithTimeout(context.Background(), 10*time.Second)
		defer c()
		return server.Shutdown(shutdown)
	}
}
