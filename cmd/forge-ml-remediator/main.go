// Command forge-ml-remediator is the in-cluster ML remediation executor
// (docs/proposals/ml-remediation.md §2). forge renders it as a Deployment
// when an env declares forge.Remediation with a mode other than off; it is
// published as ghcr.io/reliant-labs/forge-ml-remediator by forge's release.
//
// Configuration is the environment the render sets:
//
//	FORGE_ML_REMEDIATION_POLICY  the mounted policy.json (default /etc/forge-ml-remediation/policy.json)
//	FORGE_CONTROL_PLANE_URL      the control plane; empty runs offline (Events only)
//	FORGE_ORG_ID                 the org (optional: the token exchange names it)
//	FORGE_CLUSTER_ID             the connected cluster's name
//	POD_NAMESPACE, POD_NAME      the downward API: the Lease's namespace and the leader identity
package main

import (
	"flag"
	"fmt"
	"os"

	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/reliant-labs/forge/internal/buildinfo"
	"github.com/reliant-labs/forge/internal/mlremediator"
)

// The paths the render mounts.
const (
	defaultPolicyPath = "/etc/forge-ml-remediation/policy.json"
	tokenPath         = "/var/run/secrets/forge.dev/ml-remediator/token"
	keyPath           = "/var/run/secrets/forge.dev/ml-remediator-key/token"
	leaseName         = "forge-ml-remediator"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "forge-ml-remediator:", err)
		os.Exit(1)
	}
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func run() error {
	probe := flag.String("health-probe-bind-address", ":8081", "the health probe address")
	version := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *version {
		fmt.Println(buildinfo.Version())
		return nil
	}
	ctrl.SetLogger(zap.New())
	log := ctrl.Log.WithName("forge-ml-remediator")

	policy, err := mlremediator.LoadPolicy(env("FORGE_ML_REMEDIATION_POLICY", defaultPolicyPath))
	if err != nil {
		return err
	}
	ns := env("POD_NAMESPACE", "forge-ml-remediation")
	identity := env("POD_NAME", "forge-ml-remediator")
	cfg := ctrl.GetConfigOrDie()
	cfg.UserAgent = "forge-ml-remediator/" + buildinfo.Version()
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                  clientgoscheme.Scheme,
		LeaderElection:          true,
		LeaderElectionID:        leaseName,
		LeaderElectionNamespace: ns,
		Metrics:                 metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress:  *probe,
	})
	if err != nil {
		return err
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	ex := &mlremediator.Executor{
		Policy: policy, Version: buildinfo.Version(), Identity: identity, Namespace: ns,
		Cache: mgr.GetCache(), Reader: mgr.GetCache(), Kube: kube, Discovery: kube.Discovery(),
		CP: &mlremediator.Client{BaseURL: os.Getenv("FORGE_CONTROL_PLANE_URL"), OrgID: os.Getenv("FORGE_ORG_ID"),
			ClusterID: os.Getenv("FORGE_CLUSTER_ID"), TokenPath: tokenPath, KeyPath: keyPath},
		Log: log,
	}
	ctx := ctrl.SetupSignalHandler()
	if err := ex.Init(ctx); err != nil {
		return err
	}
	if err := mgr.Add(ex); err != nil {
		return err
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return err
	}
	log.Info("starting", "version", buildinfo.Version(), "mode", policy.Mode, "cluster", policy.Cluster,
		"policy_digest", policy.Digest(), "control_plane", os.Getenv("FORGE_CONTROL_PLANE_URL") != "")
	return mgr.Start(ctx)
}
