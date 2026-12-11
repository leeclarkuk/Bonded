package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/leeclarkuk/Bonded/internal/controller"
	"github.com/leeclarkuk/Bonded/internal/version"
)

// cluster is how to reach a cluster.
type cluster struct {
	kubeconfig, context string
	inCluster           bool
}

func (c *cluster) flags(fs *flag.FlagSet) {
	fs.StringVar(&c.kubeconfig, "kubeconfig", "", "kubeconfig file (default: $KUBECONFIG or ~/.kube/config)")
	fs.StringVar(&c.context, "context", "", "kubeconfig context")
	fs.BoolVar(&c.inCluster, "in-cluster", false, "use the pod's service account")
}

// clients connects to the cluster.
func (c *cluster) clients() (dynamic.Interface, discovery.CachedDiscoveryInterface, error) {
	var cfg *rest.Config
	var err error
	if c.inCluster {
		cfg, err = rest.InClusterConfig()
	} else {
		rules := clientcmd.NewDefaultClientConfigLoadingRules()
		if c.kubeconfig != "" {
			rules.ExplicitPath = c.kubeconfig
		}
		cfg, err = clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules,
			&clientcmd.ConfigOverrides{CurrentContext: c.context}).ClientConfig()
	}
	if err != nil {
		return nil, nil, err
	}
	cfg.UserAgent = "bonded"
	// A check lists about 30 kinds; client-go's default of 5 QPS would
	// make each admission review take seconds.
	cfg.QPS, cfg.Burst = 50, 100
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, nil, err
	}
	disc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, nil, err
	}
	return dyn, memory.NewMemCacheClient(disc), nil
}

// runController runs the status controller and the admission webhook.
func runController(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("controller", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cl cluster
	cl.flags(fs)
	resync := fs.Duration("resync", 30*time.Second, "recheck every DataBoundary at least this often")
	addr := fs.String("webhook-addr", ":9443", "webhook listen address; empty turns the webhook off")
	certDir := fs.String("cert-dir", "/certs", "directory holding tls.crt and tls.key for the webhook")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	log := slog.New(slog.NewJSONHandler(stderr, nil))
	dyn, disc, err := cl.clients()
	if err != nil {
		fmt.Fprintln(stderr, "bonded:", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	c := &controller.Controller{Client: dyn, Discovery: disc, Resync: *resync, Log: log}
	go refresh(ctx, disc, *resync)
	errc := make(chan error, 1)
	if *addr != "" {
		mux := http.NewServeMux()
		mux.Handle("/validate", &controller.Webhook{Load: c.Load, Shown: 3})
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
		srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			log.Info("webhook listening", "addr", *addr)
			err := srv.ListenAndServeTLS(filepath.Join(*certDir, "tls.crt"), filepath.Join(*certDir, "tls.key"))
			if !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
		defer func() {
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(sctx)
		}()
	}
	go c.Run(ctx)
	log.Info("controller started", "version", version.Version, "commit", version.Commit, "resync", resync.String())
	select {
	case <-ctx.Done():
		return 0
	case err := <-errc:
		fmt.Fprintln(stderr, "bonded: webhook:", err)
		return 1
	}
}

// refresh drops the discovery cache now and then, so a CRD installed
// after the start is seen.
func refresh(ctx context.Context, disc discovery.CachedDiscoveryInterface, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			disc.Invalidate()
		}
	}
}
