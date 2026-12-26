package k8

import (
	"context"
	"fmt"
	"time"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

// IsServerPod tells a game server's pod (CreateServerPod) from anything else that
// runs in the namespace.
func IsServerPod(pod *v1.Pod) bool {
	return pod != nil && pod.Labels["app"] == pod.Name && pod.Labels["hostport"] != ""
}

// WatchServerPods calls changed with a pod's name whenever one is made, changes or
// goes, and once for each there is at the start. It returns when it has those.
func WatchServerPods(ctx context.Context, changed func(name string)) error {
	client := getWatchClient()
	if client == nil {
		return fmt.Errorf("K8 Error: Cluster Not Running")
	}
	factory := informers.NewSharedInformerFactoryWithOptions(client, 0, informers.WithNamespace(namespace))
	pods := factory.Core().V1().Pods().Informer()
	tell := func(object any) {
		if gone, ok := object.(cache.DeletedFinalStateUnknown); ok {
			object = gone.Obj
		}
		if pod, ok := object.(*v1.Pod); ok && IsServerPod(pod) {
			changed(pod.Name)
		}
	}
	if _, err := pods.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: tell, DeleteFunc: tell, UpdateFunc: func(_, now any) { tell(now) },
	}); err != nil {
		return err
	}
	factory.Start(ctx.Done())
	if !cache.WaitForCacheSync(ctx.Done(), pods.HasSynced) {
		return fmt.Errorf("K8 Error: pods could not be listed")
	}
	return nil
}

// Lead runs work while this process holds the lease `name`, one process at a time in
// the cluster. It waits for its turn, and returns when ctx ends or the lease is
// lost; work's context ends then too.
func Lead(ctx context.Context, name, identity string, work func(context.Context)) error {
	client := getClient()
	if client == nil {
		return fmt.Errorf("K8 Error: Cluster Not Running")
	}
	elector, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Name: name,
		Lock: &resourcelock.LeaseLock{
			LeaseMeta:  metav1.ObjectMeta{Name: name, Namespace: namespace},
			Client:     client.CoordinationV1(),
			LockConfig: resourcelock.ResourceLockConfig{Identity: identity},
		},
		LeaseDuration: 15 * time.Second, RenewDeadline: 10 * time.Second, RetryPeriod: 2 * time.Second,
		ReleaseOnCancel: true,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: work,
			OnStoppedLeading: func() {},
		},
	})
	if err != nil {
		return err
	}
	elector.Run(ctx)
	return ctx.Err()
}
