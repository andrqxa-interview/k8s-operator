// Command managed-database-operator runs the ManagedDatabase controller.
package main

import (
	"flag"
	"os"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"managed-database-operator/api/v1alpha1"
	operator "managed-database-operator/internal/controller"
	"managed-database-operator/internal/provisioner"
)

func main() {
	apiURL := flag.String("api-url", "http://localhost:8080", "base URL of the provisioning API")
	flag.Parse()
	ctrl.SetLogger(zap.New())
	if err := run(*apiURL); err != nil {
		ctrl.Log.Error(err, "operator stopped")
		os.Exit(1)
	}
}

func run(apiURL string) error {
	api, err := provisioner.New(apiURL)
	if err != nil {
		return err
	}
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return err
	}
	config, err := ctrl.GetConfig()
	if err != nil {
		return err
	}
	mgr, err := ctrl.NewManager(config, ctrl.Options{
		Scheme:  scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
	})
	if err != nil {
		return err
	}
	err = ctrl.NewControllerManagedBy(mgr).
		// Our own status writes must not cut a backoff short.
		For(&v1alpha1.ManagedDatabase{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		WithOptions(controller.Options{
			RateLimiter: workqueue.NewTypedItemExponentialFailureRateLimiter[reconcile.Request](time.Second, time.Minute),
		}).
		Complete(&operator.Reconciler{Client: mgr.GetClient(), API: api})
	if err != nil {
		return err
	}
	return mgr.Start(ctrl.SetupSignalHandler())
}
