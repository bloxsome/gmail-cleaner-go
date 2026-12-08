package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/bloxsome/gmail-cleaner-go/internal/auth"
	"github.com/bloxsome/gmail-cleaner-go/internal/config"
	"github.com/bloxsome/gmail-cleaner-go/internal/gmail"
	"github.com/bloxsome/gmail-cleaner-go/internal/server"
	"github.com/bloxsome/gmail-cleaner-go/internal/state"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("Failed to load configuration: %v", err)
	}

	fmt.Println(strings.Repeat("=", 60))
	fmt.Println(cfg.AppName)
	fmt.Println(strings.Repeat("=", 60))

	if !cfg.IsLoopbackBind() && !cfg.WebAuth && cfg.AuthToken == "" {
		log.Fatalf("Refusing to bind to non-loopback address %q without AUTH_TOKEN set. Set AUTH_TOKEN to enable authenticated remote access.", cfg.BindHost)
	}

	st := state.New()
	authMgr := auth.NewManager(cfg, st)

	if !authMgr.HasCredentials() {
		cwd, _ := os.Getwd()
		fmt.Printf("\nERROR: %s not found!\n", cfg.CredentialsFile)
		fmt.Println("\nSetup instructions:")
		fmt.Println("1. Go to https://console.cloud.google.com/")
		fmt.Println("2. Create project -> Enable Gmail API")
		fmt.Println("3. Create OAuth credentials (Desktop app)")
		fmt.Println("4. Download JSON -> rename to credentials.json")
		fmt.Printf("5. Put credentials.json in: %s\n", cwd)
		fmt.Println("   (Or set the GOOGLE_CREDENTIALS environment variable)")
		fmt.Println("\nExiting. Please add credentials.json and try again.")
		os.Exit(1)
	}

	fmt.Printf("\n%s found!\n", cfg.CredentialsFile)

	appCtx, appCancel := context.WithCancel(context.Background())
	defer appCancel()

	gmailSvc := gmail.NewService(st, authMgr.GetGmailClient)
	srv, err := server.New(cfg, st, authMgr, gmailSvc)
	if err != nil {
		log.Fatalf("Failed to initialize HTTP server: %v", err)
	}
	srv.SetAppContext(appCtx)

	url := fmt.Sprintf("http://127.0.0.1:%d", cfg.Port)
	fmt.Printf("\nServer listening at: http://%s:%d\n", cfg.BindHost, cfg.Port)
	fmt.Println("   (Keep this terminal open)")
	fmt.Println("\n   Press Ctrl+C to stop")

	if !cfg.PortExplicit && !cfg.WebAuth {
		go func() {
			time.Sleep(1 * time.Second)
			_ = openBrowser(url)
		}()
	}

	httpServer := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", cfg.BindHost, cfg.Port),
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	errCh := make(chan error, 1)
	go func() {
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			log.Fatalf("HTTP server error: %v", err)
		}
	case sig := <-sigCh:
		fmt.Printf("\nReceived %s, shutting down gracefully...\n", sig)
		appCancel()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(ctx); err != nil {
			log.Printf("Graceful shutdown error: %v", err)
		}
	}
}

func openBrowser(url string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", url).Start()
	case "linux":
		return exec.Command("xdg-open", url).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	default:
		return nil
	}
}
