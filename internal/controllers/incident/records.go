package incident

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/krateo-platformops/provider-runtime/pkg/logging"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

// A record lives in another namespace than its IncidentApply, so an owner reference cannot delete
// it. It is deleted by the controller with the IncidentApply (Delete, and the TTL), and, for the
// case where that did not happen (a failed delete, a force-deleted object), swept here: a record
// whose IncidentApply no longer exists, or exists with another UID, goes.

// RecordSweeper deletes the output records of IncidentApplies that are gone.
type RecordSweeper struct {
	kube      client.Client
	reader    client.Reader
	namespace string
	log       logging.Logger
}

// NewRecordSweeper returns a sweeper of the records in namespace.
func NewRecordSweeper(kube client.Client, reader client.Reader, namespace string, log logging.Logger) *RecordSweeper {
	return &RecordSweeper{kube: kube, reader: reader, namespace: namespace, log: log}
}

// SetupRecordSweeper adds the sweeper to the manager. It runs on the leader.
func SetupRecordSweeper(mgr ctrl.Manager, c ApplyConfig, log logging.Logger) error {
	every := c.RecordSweepInterval
	if every <= 0 {
		every = 10 * time.Minute
	}
	s := NewRecordSweeper(mgr.GetClient(), mgr.GetAPIReader(), c.RecordsNamespace, log)
	return mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			if err := s.Sweep(ctx); err != nil {
				log.Info("apply output records not swept", "error", err.Error())
			}
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
			}
		}
	}))
}

// Sweep deletes every record whose IncidentApply is gone.
func (s *RecordSweeper) Sweep(ctx context.Context) error {
	var cms corev1.ConfigMapList
	if err := s.reader.List(ctx, &cms, client.InNamespace(s.namespace), client.MatchingLabels{LabelManagedBy: managedBy}); err != nil {
		return fmt.Errorf("cannot list the output records: %w", err)
	}
	var first error
	for i := range cms.Items {
		cm := &cms.Items[i]
		ns, name, uid := cm.Annotations[annotationApplyNamespace], cm.Annotations[annotationApplyName], cm.Labels[labelApplyUID]
		if ns == "" || name == "" || uid == "" {
			continue
		}
		var ia v1alpha1.IncidentApply
		err := s.reader.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &ia)
		if err == nil && string(ia.UID) == uid {
			continue
		}
		if err != nil && !apierrors.IsNotFound(err) {
			if first == nil {
				first = fmt.Errorf("cannot read IncidentApply %s/%s: %w", ns, name, err)
			}
			continue
		}
		if err := s.kube.Delete(ctx, cm); client.IgnoreNotFound(err) != nil && first == nil {
			first = fmt.Errorf("cannot delete record %s: %w", cm.Name, err)
			continue
		}
		s.log.Info("deleted an output record whose IncidentApply is gone", "record", cm.Name, "incidentapply", ns+"/"+name)
	}
	return first
}
