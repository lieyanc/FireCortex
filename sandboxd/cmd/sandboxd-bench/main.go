package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/lieyanc/FireCortex/sandboxd/test/bench"
)

func main() {
	var (
		endpoint      = flag.String("endpoint", "", "Live sandboxd endpoint (unix:///..., http://..., https://...); empty launches embedded dev-local server")
		authToken     = flag.String("auth-token", "", "Bearer token for live sandboxd (or SANDBOXD_AUTH_TOKEN env)")
		tlsCA         = flag.String("tls-ca", "", "Optional TLS CA certificate PEM for https:// endpoint")
		tlsCert       = flag.String("tls-cert", "", "Optional mTLS client certificate PEM")
		tlsKey        = flag.String("tls-key", "", "Optional mTLS client private key PEM")
		conversations = flag.Int("conversations", 300, "Number of concurrent virtual conversations")
		shellRatio    = flag.Float64("shell-ratio", 0.20, "Fraction of conversations performing shell_exec vs zero-sandbox workspace FS (0.0..1.0)")
		maxSandboxes  = flag.Int("max-sandboxes", 60, "Global sandbox slot cap (embedded mode)")
		warmPool      = flag.Int("warm-pool", 10, "Warm pool target count (embedded mode)")
		maxQueue      = flag.Int("max-queue", 300, "Bounded wait queue depth (embedded mode)")
		idleTTL       = flag.Duration("idle-ttl", 30*time.Second, "Idle sandbox TTL (embedded mode)")
		queueTimeout  = flag.Duration("queue-timeout", 30*time.Second, "Wait queue timeout (embedded mode)")
		duration      = flag.Duration("duration", 0, "Run duration when -rounds is 0 (defaults to 10s if both -rounds and -duration are 0)")
		rounds        = flag.Int("rounds", 0, "Fixed number of rounds per conversation (overrides -duration when > 0)")
		thinkDelay    = flag.Duration("think-delay", 10*time.Millisecond, "Simulated LLM think pause between rounds per conversation")
		timeout       = flag.Duration("timeout", 3*time.Minute, "Overall benchmark safety timeout")
		format        = flag.String("format", "text", "Output format: text or json")
	)
	flag.Parse()

	token := *authToken
	if token == "" && *endpoint != "" {
		token = os.Getenv("SANDBOXD_AUTH_TOKEN")
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	report, err := bench.Run(ctx, bench.Config{
		Endpoint:      *endpoint,
		AuthToken:     token,
		TLSCAFile:     *tlsCA,
		TLSCertFile:   *tlsCert,
		TLSKeyFile:    *tlsKey,
		Conversations: *conversations,
		ShellRatio:    *shellRatio,
		MaxSandboxes:  *maxSandboxes,
		WarmPool:      *warmPool,
		MaxQueue:      *maxQueue,
		IdleTTL:       *idleTTL,
		QueueTimeout:  *queueTimeout,
		Duration:      *duration,
		Rounds:        *rounds,
		ThinkDelay:    *thinkDelay,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "sandboxd-bench error: %v\n", err)
		os.Exit(2)
	}

	switch strings.ToLower(strings.TrimSpace(*format)) {
	case "json":
		raw, err := report.FormatJSON()
		if err != nil {
			fmt.Fprintf(os.Stderr, "encode json report: %v\n", err)
			os.Exit(2)
		}
		fmt.Println(string(raw))
	case "text", "":
		fmt.Print(report.FormatText())
	default:
		fmt.Fprintf(os.Stderr, "unsupported format %q (expected text or json)\n", *format)
		os.Exit(2)
	}

	if report.FailedOps > 0 {
		os.Exit(1)
	}
}
