package k8

import (
	"context"
	"fmt"
	"sync/atomic"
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

// WatchEvents calls seen with each event the cluster keeps, with each new one, and with
// all of them again every `again`. It does not wait for the first.
func WatchEvents(ctx context.Context, again time.Duration, seen func(*v1.Event)) error {
	client := getWatchClient()
	if client == nil {
		return fmt.Errorf("K8 Error: Cluster Not Running")
	}
	factory := informers.NewSharedInformerFactoryWithOptions(client, again, informers.WithNamespace(namespace))
	tell := func(object any) {
		if event, ok := object.(*v1.Event); ok {
			seen(event)
		}
	}
	if _, err := factory.Core().V1().Events().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: tell, UpdateFunc: func(_, now any) { tell(now) },
	}); err != nil {
		return err
	}
	factory.Start(ctx.Done())
	return nil
}

// Work that was told to end gets this long: when its process stops, inside the
// cluster's 30 s; when the lease was lost, before another can have it.
const (
	stopWait = 20 * time.Second
	lostWait = 4 * time.Second
)

// Lead runs work while this process holds the lease `name`, one process at a time in
// the cluster. It waits for its turn. When ctx ends, so does work's context, and the
// lease is given up once work has returned; Lead then returns nil. Losing the lease is
// an error, and ends work's context too.
func Lead(ctx context.Context, name, identity string, work func(context.Context)) error {
	client := getClient()
	if client == nil {
		return fmt.Errorf("K8 Error: Cluster Not Running")
	}
	lease, giveUp := context.WithCancel(context.WithoutCancel(ctx))
	defer giveUp()
	var leading atomic.Bool
	ended := make(chan struct{})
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
			OnStartedLeading: func(held context.Context) {
				leading.Store(true)
				defer close(ended)
				working, stop := context.WithCancel(held)
				defer stop()
				defer context.AfterFunc(ctx, stop)()
				work(working)
			},
			OnStoppedLeading: func() {},
		},
	})
	if err != nil {
		return err
	}
	defer context.AfterFunc(ctx, func() {
		if leading.Load() {
			waitFor(ended, stopWait)
		}
		giveUp()
	})()
	elector.Run(lease)
	if ctx.Err() != nil {
		return nil
	}
	if leading.Load() {
		waitFor(ended, lostWait)
	}
	return fmt.Errorf("the lead was lost")
}

func waitFor(ended <-chan struct{}, limit time.Duration) {
	select {
	case <-ended:
	case <-time.After(limit):
	}
}
