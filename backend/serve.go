package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

func runServer(dataDir string) error {
	if err := os.MkdirAll(filepath.Join(dataDir, "run"), 0700); err != nil {
		return err
	}

	lockPath := filepath.Join(dataDir, "run", "daemon.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lockFile.Close()
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		log.Printf("supervisor is already running")
		return nil
	}

	d, err := newDaemon(dataDir)
	if err != nil {
		return err
	}

	socketPath := filepath.Join(dataDir, "run", "control.sock")
	_ = os.Remove(socketPath)
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		return err
	}
	if err := os.Chmod(socketPath, 0600); err != nil {
		_ = listener.Close()
		return err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/rpc", d.handleRPC)
	srv := &http.Server{Handler: mux}

	pidPath := filepath.Join(dataDir, "run", "daemon.pid")
	_ = os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())+"\n"), 0600)

	serveErr := make(chan error, 1)
	go func() {
		err := srv.Serve(listener)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	log.Printf("Termux Services supervisor v%s started (pid %d, data %s)", appVersion, os.Getpid(), dataDir)
	d.initialize()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)

	select {
	case sig := <-sigCh:
		log.Printf("received signal %s, shutting down", sig)
	case <-d.shutdownCh:
		log.Printf("shutdown requested")
	case err := <-serveErr:
		log.Printf("control server error: %v", err)
	}

	d.mu.Lock()
	d.shuttingDown = true
	d.mu.Unlock()
	d.requestShutdown()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = srv.Shutdown(ctx)
	cancel()

	d.shutdownAll()
	_ = os.Remove(socketPath)
	_ = os.Remove(pidPath)
	log.Printf("supervisor stopped")
	return nil
}
