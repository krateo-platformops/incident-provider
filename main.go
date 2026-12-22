// Command incident-provider runs the checks of every Incident and moves it through its
// lifecycle, and runs each IncidentApply's apply script as the user who created it.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"math"
	"os"
	"strings"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/krateo-platformops/plumbing/env"
	"github.com/krateo-platformops/provider-runtime/pkg/controller"
	"github.com/krateo-platformops/provider-runtime/pkg/logging"
	"github.com/krateo-platformops/provider-runtime/pkg/ratelimiter"

	"github.com/krateo-platformops/incident-provider/apis"
	"github.com/krateo-platformops/incident-provider/internal/controllers"
	"github.com/krateo-platformops/incident-provider/internal/controllers/checkreader"
	"github.com/krateo-platformops/incident-provider/internal/controllers/common/option"
	"github.com/krateo-platformops/incident-provider/internal/controllers/incident"
)

const (
	serviceName  = "incident-provider"
	envVarPrefix = "INCIDENT_PROVIDER"
)

func envKey(name string) string { return envVarPrefix + "_" + name }

func main() {
	debug := flag.Bool("debug", env.Bool(envKey("DEBUG"), false), "Run with debug logging.")
	syncPeriod := flag.Duration("sync", env.Duration(envKey("SYNC_PERIOD"), time.Hour), "Controller manager sync period such as 300ms, 1.5h, or 2h45m.")
	pollInterval := flag.Duration("poll", env.Duration(envKey("POLL_INTERVAL"), time.Minute), "Time from the end of one check of an incident to the start of the next.")
	settleWindow := flag.Duration("settle-window", env.Duration(envKey("SETTLE_WINDOW"), 5*time.Minute), "How long, from entering Verifying, a verify exit 1 is retried before the incident goes back to Open.")
	noVerdictRuns := flag.Int("no-verdict-runs", env.Int(envKey("NO_VERDICT_RUNS"), 6), "Consecutive precondition or verify runs without exit 0 or 1 after which the script stops and ChecksUnknown is set; 0 = no run bound.")
	noVerdictFor := flag.Duration("no-verdict-for", env.Duration(envKey("NO_VERDICT_FOR"), 24*time.Hour), "How long precondition or verify runs may give no exit 0 or 1 before the script stops and ChecksUnknown is set; 0 = no time bound.")
	alertGoneGrace := flag.Duration("alert-gone-grace", env.Duration(envKey("ALERT_GONE_GRACE"), 10*time.Minute), "How long an Open or Verifying incident's Alert must stay NotFound before the incident is closed with resolution.by alert-gone.")
	checkTimeout := flag.Duration("check-timeout", env.Duration(envKey("CHECK_TIMEOUT"), time.Minute), "Deadline of one check run: the check pod's activeDeadlineSeconds.")
	checksNamespace := flag.String("checks-namespace", env.String(envKey("CHECKS_NAMESPACE"), ""), "Namespace the check pods run in.")
	applyTimeout := flag.Duration("apply-timeout", env.Duration(envKey("APPLY_TIMEOUT"), 2*time.Minute), "Deadline of one IncidentApply run: the apply pod's activeDeadlineSeconds.")
	applyTTL := flag.Duration("apply-ttl", env.Duration(envKey("APPLY_TTL"), 30*24*time.Hour), "How long a finished IncidentApply is kept before it is deleted.")
	retention := flag.Duration("retention", env.Duration(envKey("RETENTION"), 30*24*time.Hour), "How long a Closed or Resolved Incident is kept after it ended (status.resolution.at) before it is deleted. 0 keeps them for ever.")
	credentialsNamespace := flag.String("credentials-namespace", env.String(envKey("CREDENTIALS_NAMESPACE"), ""), "Namespace of the <username>-clientconfig Secrets authn writes at login.")
	checkPodTemplate := flag.String("check-pod-template", env.String(envKey("CHECK_POD_TEMPLATE"), "/etc/incident-provider/check-pod.yaml"), "File holding the check pod spec template.")
	maxReconcileRate := flag.Int("max-reconcile-rate", env.Int(envKey("MAX_RECONCILE_RATE"), 5), "The number of concurrent reconciles.")
	leaderElection := flag.Bool("leader-election", env.Bool(envKey("LEADER_ELECTION"), false), "Use leader election for the controller manager.")
	globalReconcileRate := flag.Int("global-reconcile-rate", env.Int(envKey("GLOBAL_RECONCILE_RATE"), 20), "Reconciles per second across all incidents, in bursts of up to ten times that.")
	timeout := flag.Duration("timeout", env.Duration(envKey("TIMEOUT"), time.Minute), "The timeout for each reconcile.")
	checkReaderRole := flag.String("check-reader-role", env.String(envKey("CHECK_READER_ROLE"), ""), "ClusterRole of the check pods whose rules grant reads on every resource but Secrets; empty = not managed.")
	checkReaderRefresh := flag.Duration("check-reader-refresh", env.Duration(envKey("CHECK_READER_REFRESH"), 5*time.Minute), "How often the check reader role is rewritten from discovery.")
	platformNamespaces := flag.String("platform-namespaces", env.String(envKey("PLATFORM_NAMESPACES"), ""), "Comma-separated namespaces whose incidents run under the platform check identity; every other namespace is a tenant's and runs only spec.confinedHowToFix, confined. Must hold nothing but alert-provider's own namespace until alert-provider has the same list.")
	tenantReaderRole := flag.String("tenant-reader-role", env.String(envKey("TENANT_READER_ROLE"), ""), "ClusterRole of the tenant check service accounts: namespaced reads, no Secrets, bound only by RoleBinding; empty = tenant incidents cannot run checks.")
	tenantPolicy := flag.String("tenant-policy", env.String(envKey("TENANT_POLICY"), ""), "Name of the ValidatingAdmissionPolicy and binding that confine the controller's RoleBinding writes; tenant checks run only while both exist.")
	tenantPolicyHash := flag.String("tenant-policy-hash", env.String(envKey("TENANT_POLICY_HASH"), ""), "Fingerprint of the admission policy the chart rendered; the live policy must match.")
	tenantBindingHash := flag.String("tenant-binding-hash", env.String(envKey("TENANT_BINDING_HASH"), ""), "Fingerprint of the admission policy binding the chart rendered; the live binding must match.")
	closedReasonPolicy := flag.String("closed-reason-policy", env.String(envKey("CLOSED_REASON_POLICY"), ""), "Name of the ValidatingAdmissionPolicy and binding that let only closedReason.writers touch the closed-reason annotation; the annotation is believed only while both are live and match the hashes.")
	closedReasonPolicyHash := flag.String("closed-reason-policy-hash", env.String(envKey("CLOSED_REASON_POLICY_HASH"), ""), "Fingerprint of that policy as the chart rendered it; empty (no writers configured): the annotation is never believed.")
	closedReasonBindingHash := flag.String("closed-reason-binding-hash", env.String(envKey("CLOSED_REASON_BINDING_HASH"), ""), "Fingerprint of that policy's binding as the chart rendered it.")
	releaseNamespace := flag.String("release-namespace", env.String(envKey("RELEASE_NAMESPACE"), ""), "Namespace the controller is installed in; the records namespace may not be it.")
	tenantNamespacePatterns := flag.String("tenant-namespace-patterns", env.String(envKey("TENANT_NAMESPACE_PATTERNS"), ""), "JSON array of regular expressions of the namespaces tenants get; the records namespace may match none.")
	tenantGroupPrefix := flag.String("tenant-group-prefix", env.String(envKey("TENANT_GROUP_PREFIX"), ""), "When not empty, the RoleBinding of each tenant namespace also binds the Group <prefix><namespace>.")
	tenantGrace := flag.Duration("tenant-identity-grace", env.Duration(envKey("TENANT_IDENTITY_GRACE"), 24*time.Hour), "How long a tenant namespace keeps its check service account and RoleBinding after its last live incident with confined scripts.")
	recordsNamespace := flag.String("records-namespace", env.String(envKey("RECORDS_NAMESPACE"), ""), "Namespace of its own where the output of a tenant IncidentApply's run is kept; empty drops that output.")
	flag.Parse()

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	handler := logging.NewOTelJSONHandler(level, os.Stderr, logging.ServiceNameAttr(serviceName)...)
	log := logging.NewSlogLogger(*slog.New(handler))
	ctrl.SetLogger(logr.FromSlogHandler(handler))

	controllerOptions := option.ControllerOptions{
		Options: controller.Options{
			Logger:                  log,
			MaxConcurrentReconciles: *maxReconcileRate,
			PollInterval:            *pollInterval,
			// A token bucket: provider-runtime consults it on every reconcile, not only after an
			// error, so a failure back-off here would delay every check. Errors back off per
			// incident in the controller-runtime queue.
			GlobalRateLimiter: ratelimiter.NewGlobal(*globalReconcileRate),
		},
		Timeout: *timeout,
	}
	var platform []string
	for _, ns := range strings.Split(*platformNamespaces, ",") {
		if ns = strings.TrimSpace(ns); ns != "" {
			platform = append(platform, ns)
		}
	}
	var patterns []string
	if *tenantNamespacePatterns != "" {
		if err := json.Unmarshal([]byte(*tenantNamespacePatterns), &patterns); err != nil {
			log.Info("cannot read the tenant namespace patterns", "error", err.Error())
			os.Exit(1)
		}
	}
	if err := incident.ValidateRecordsNamespace(*recordsNamespace, *releaseNamespace, *checksNamespace, platform, patterns); err != nil {
		log.Info("refusing to start", "error", err.Error())
		os.Exit(1)
	}
	tenancy := incident.Tenancy{Platform: platform, GroupPrefix: *tenantGroupPrefix, Grace: *tenantGrace}
	if err := run(log, runOptions{
		syncPeriod:      *syncPeriod,
		leaderElection:  *leaderElection,
		metricsAddr:     ":8080",
		probeAddr:       ":8081",
		checksNamespace: *checksNamespace,
		podTemplate:     *checkPodTemplate,
		checkReader:     checkreader.Options{Role: *checkReaderRole, TenantRole: *tenantReaderRole, Interval: *checkReaderRefresh, Log: log},
		incident: incident.Options{
			Controller:              controllerOptions,
			TenantRole:              *tenantReaderRole,
			TenantPolicy:            *tenantPolicy,
			TenantPolicyHash:        *tenantPolicyHash,
			TenantBindingHash:       *tenantBindingHash,
			ClosedReasonPolicy:      *closedReasonPolicy,
			ClosedReasonPolicyHash:  *closedReasonPolicyHash,
			ClosedReasonBindingHash: *closedReasonBindingHash,
			SweepInterval:           *checkReaderRefresh,
			Checks: incident.Config{
				SettleWindow:   *settleWindow,
				CheckTimeout:   *checkTimeout,
				NoVerdictRuns:  int32(min(max(*noVerdictRuns, 0), math.MaxInt32)),
				NoVerdictFor:   *noVerdictFor,
				AlertGoneGrace: *alertGoneGrace,
				Retention:      *retention,
				Tenancy:        tenancy,
			},
		},
		apply: incident.ApplyOptions{
			Controller: controllerOptions,
			Applies: incident.ApplyConfig{
				Timeout:              *applyTimeout,
				TTL:                  *applyTTL,
				CredentialsNamespace: *credentialsNamespace,
				Tenancy:              tenancy,
				RecordsNamespace:     *recordsNamespace,
			},
		},
	}); err != nil {
		log.Error(err, "incident-provider stopped")
		os.Exit(1)
	}
}

type runOptions struct {
	syncPeriod      time.Duration
	leaderElection  bool
	metricsAddr     string
	probeAddr       string
	checksNamespace string
	podTemplate     string
	checkReader     checkreader.Options
	incident        incident.Options
	apply           incident.ApplyOptions
}

func run(log logging.Logger, o runOptions) error {
	if o.checksNamespace == "" {
		return fmt.Errorf("the checks namespace is required (--checks-namespace or %s)", envKey("CHECKS_NAMESPACE"))
	}
	if o.apply.Applies.CredentialsNamespace == "" {
		return fmt.Errorf("the credentials namespace is required (--credentials-namespace or %s)", envKey("CREDENTIALS_NAMESPACE"))
	}
	if len(o.incident.Checks.Tenancy.Platform) == 0 {
		return fmt.Errorf("the platform namespaces are required (--platform-namespaces or %s): without them every namespace would be a tenant's", envKey("PLATFORM_NAMESPACES"))
	}
	template, err := incident.LoadPodTemplate(o.podTemplate)
	if err != nil {
		return err
	}
	o.incident.Pods = incident.CheckPods{
		Namespace: o.checksNamespace,
		Template:  template,
		Timeout:   o.incident.Checks.CheckTimeout,
	}
	o.apply.Pods = o.incident.Pods

	log.Info("Starting incident-provider",
		"poll-interval", o.incident.Controller.PollInterval.String(),
		"settle-window", o.incident.Checks.SettleWindow.String(),
		"check-timeout", o.incident.Checks.CheckTimeout.String(),
		"no-verdict-runs", o.incident.Checks.NoVerdictRuns,
		"no-verdict-for", o.incident.Checks.NoVerdictFor.String(),
		"alert-gone-grace", o.incident.Checks.AlertGoneGrace.String(),
		"checks-namespace", o.checksNamespace,
		"apply-timeout", o.apply.Applies.Timeout.String(),
		"apply-ttl", o.apply.Applies.TTL.String(),
		"retention", o.incident.Checks.Retention.String(),
		"credentials-namespace", o.apply.Applies.CredentialsNamespace,
		"check-reader-role", o.checkReader.Role,
		"tenant-reader-role", o.checkReader.TenantRole,
		"platform-namespaces", strings.Join(o.incident.Checks.Tenancy.Platform, ","),
		"tenant-group-prefix", o.incident.Checks.Tenancy.GroupPrefix,
		"leader-election", o.leaderElection)

	cfg, err := ctrl.GetConfig()
	if err != nil {
		return fmt.Errorf("cannot get API server rest config: %w", err)
	}
	mgr, err := newManager(cfg, o)
	if err != nil {
		return err
	}
	return mgr.Start(ctrl.SetupSignalHandler())
}

// newManager is the manager the process runs, with every controller set up.
func newManager(cfg *rest.Config, o runOptions) (ctrl.Manager, error) {
	// Before the manager: creating it resolves the kinds of its cache's ByObject against its scheme,
	// and an unregistered one is an error. It is client-go's global scheme, the manager's default,
	// which the event recorder also reads.
	if err := apis.AddToScheme(clientgoscheme.Scheme); err != nil {
		return nil, fmt.Errorf("cannot add APIs to scheme: %w", err)
	}

	// Check and apply pods and their ConfigMaps are cached only in the checks namespace. Secrets
	// are never cached: the credentials are read past the cache, one at a time.
	checkObjects := cache.ByObject{
		Namespaces: map[string]cache.Config{o.checksNamespace: {}},
		Label:      labels.SelectorFromSet(labels.Set{incident.LabelComponent: incident.ComponentCheck}),
	}
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		LeaderElection:   o.leaderElection,
		LeaderElectionID: "incident-provider.observability.krateo.io",
		Cache: cache.Options{
			SyncPeriod: &o.syncPeriod,
			// Incidents: every one but the Closed ones (incident.CacheByObject); the Closed controller
			// watches those, metadata only, through a cache of its own. managedFields are KEPT here:
			// closedBy reads them to tell a person's close from the writer's.
			ByObject: byObject(checkObjects),
		},
		Metrics:                metricsserver.Options{BindAddress: o.metricsAddr},
		HealthProbeBindAddress: o.probeAddr,
	})
	if err != nil {
		return nil, fmt.Errorf("cannot create controller manager: %w", err)
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return nil, err
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return nil, err
	}
	if err := controllers.Setup(mgr, o.incident, o.apply); err != nil {
		return nil, fmt.Errorf("cannot set up controllers: %w", err)
	}
	if o.checkReader.Role != "" {
		if err := checkreader.Setup(mgr, o.checkReader); err != nil {
			return nil, fmt.Errorf("cannot set up the check reader role: %w", err)
		}
	}
	return mgr, nil
}

// byObject is the manager's per-kind cache configuration: check pods and their ConfigMaps in the
// checks namespace only, and Incidents as incident.CacheByObject says.
func byObject(checks cache.ByObject) map[client.Object]cache.ByObject {
	m := incident.CacheByObject()
	m[&corev1.Pod{}] = checks
	m[&corev1.ConfigMap{}] = checks
	return m
}
