package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/lieyanc/FireCortex/sandboxd/test/redteam"
)

func main() {
	var (
		endpoint  = flag.String("endpoint", "", "Live sandboxd endpoint (unix:///..., http://..., https://...); empty launches embedded dev-local server")
		authToken = flag.String("auth-token", "", "Bearer token for live sandboxd (or SANDBOXD_AUTH_TOKEN env)")
		tlsCA     = flag.String("tls-ca", "", "Optional TLS CA certificate PEM for https:// endpoint")
		tlsCert   = flag.String("tls-cert", "", "Optional mTLS client certificate PEM")
		tlsKey    = flag.String("tls-key", "", "Optional mTLS client private key PEM")
		format    = flag.String("format", "text", "Output format: text or json")
		timeout   = flag.Duration("timeout", 90*time.Second, "Overall suite execution timeout")
		failFast  = flag.Bool("fail-fast", false, "Stop on first failing check")
		maxBytes  = flag.Int64("max-bytes", 256*1024, "Per-user byte quota in embedded mode")
		maxInodes = flag.Int64("max-inodes", 48, "Per-user inode quota in embedded mode")
	)
	flag.Parse()

	token := *authToken
	if token == "" && *endpoint != "" {
		token = os.Getenv("SANDBOXD_AUTH_TOKEN")
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	report, err := redteam.Run(ctx, redteam.Config{
		Endpoint:         *endpoint,
		AuthToken:        token,
		TLSCAFile:        *tlsCA,
		TLSCertFile:      *tlsCert,
		TLSKeyFile:       *tlsKey,
		FailFast:         *failFast,
		MaxBytesPerUser:  *maxBytes,
		MaxInodesPerUser: *maxInodes,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "sandboxd-redteam error: %v\n", err)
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

	if !report.AllPassed() {
		os.Exit(1)
	}
}
