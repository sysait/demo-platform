package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sysait/demo-platform/prec/internal/pdflogo"
	"github.com/sysait/demo-platform/prec/internal/server"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "prec: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return runServe(nil)
	}

	switch args[0] {
	case "strip":
		return runStrip(args[1:])
	case "inspect":
		return runInspect(args[1:])
	case "serve":
		return runServe(args[1:])
	case "-h", "--help", "help":
		printUsage()
		return nil
	default:
		printUsage()
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func printUsage() {
	fmt.Println("Usage:")
	fmt.Println("  prec strip <input.pdf> [-o <output.pdf>] [--json]")
	fmt.Println("  prec inspect <input.pdf> [--json]")
	fmt.Println("  prec serve [--addr :8080]")
}

func runStrip(args []string) error {
	fs := flag.NewFlagSet("strip", flag.ContinueOnError)
	outPath := fs.String("o", "", "output PDF path (default <input>-clean.pdf)")
	asJSON := fs.Bool("json", false, "print detection and removal report as JSON")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"o": true})); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("input PDF path is required")
	}
	inPath := fs.Arg(0)
	if *outPath == "" {
		ext := filepath.Ext(inPath)
		*outPath = strings.TrimSuffix(inPath, ext) + "-clean.pdf"
	}

	data, err := os.ReadFile(inPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", inPath, err)
	}
	cleaned, report, err := pdflogo.ProcessBytes(context.Background(), data)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*outPath, cleaned, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", *outPath, err)
	}

	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(report)
	}
	fmt.Printf("processed %s -> %s (pages=%d detected=%d removed=%d)\n",
		inPath, *outPath, report.PagesProcessed, report.LogosDetected, report.LogosRemoved)
	return nil
}

func runInspect(args []string) error {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print detection report as JSON")
	if err := fs.Parse(reorderFlags(args, nil)); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("input PDF path is required")
	}
	inPath := fs.Arg(0)
	data, err := os.ReadFile(inPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", inPath, err)
	}
	report, err := pdflogo.InspectBytes(context.Background(), data)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(report)
	}
	fmt.Printf("%s: pages=%d logos_detected=%d total_xobjects=%d\n",
		inPath, report.PagesProcessed, report.LogosDetected, len(report.Detections))
	for _, d := range report.Detections {
		fmt.Printf("  page=%d name=/%s subtype=%s score=%.2f logo=%v reasons=%v\n",
			d.Page, d.Name, d.Subtype, d.Score, d.IsLogo, d.Reasons)
	}
	return nil
}

func reorderFlags(args []string, valueFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if !strings.Contains(name, "=") && valueFlags[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func runServe(args []string) error {
	defaultAddr := ":8080"
	if p := strings.TrimSpace(os.Getenv("PORT")); p != "" {
		if strings.HasPrefix(p, ":") {
			defaultAddr = p
		} else {
			defaultAddr = ":" + p
		}
	}
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", defaultAddr, "HTTP listen address")
	if err := fs.Parse(args); err != nil {
		return err
	}

	h := server.NewHandler()
	srv := &http.Server{
		Addr:              *addr,
		Handler:           h.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		fmt.Printf("prec server listening on %s\n", *addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	select {
	case err := <-errCh:
		return err
	case <-sigCh:
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(ctx)
	}
}
