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

const (
	leaseFor = 30 * time.Second
	// heldFor: work goes on this long after the last word that the lease is ours. What
	// is left of the lease is for what it is doing to end: one request to the cluster
	// may take 15 s.
	heldFor = 13 * time.Second
	// stopWait: how long work that was told to end may take, inside the cluster's 30 s.
	stopWait = 20 * time.Second
)

// Lead runs work while this process holds the lease `name`, one process at a time in
// the cluster. It waits for its turn. When ctx ends, so does work's context, and the
// lease is given up once work has returned; Lead then returns nil. Losing the lease
// ends work's context before another process can have it; that is an error, as is
// work that returns by itself.
func Lead(ctx context.Context, name, identity string, work func(context.Context)) error {
	client := getClient()
	if client == nil {
		return fmt.Errorf("K8 Error: Cluster Not Running")
	}
	working, stop := context.WithCancel(ctx)
	defer stop()
	lease, giveUp := context.WithCancel(context.WithoutCancel(ctx))
	defer giveUp()
	var leading atomic.Bool
	ended := make(chan struct{})
	finish := func() {
		stop()
		if leading.Load() {
			select {
			case <-ended:
			case <-time.After(stopWait):
			}
		}
	}
	lock := &heldLock{
		Interface: &resourcelock.LeaseLock{
			LeaseMeta:  metav1.ObjectMeta{Name: name, Namespace: namespace},
			Client:     client.CoordinationV1(),
			LockConfig: resourcelock.ResourceLockConfig{Identity: identity},
		},
		doubt:   time.AfterFunc(heldFor, stop),
		holdFor: heldFor,
		finish:  finish,
	}
	lock.doubt.Stop()
	defer lock.doubt.Stop()
	elector, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Name: name, Lock: lock,
		LeaseDuration: leaseFor, RenewDeadline: 10 * time.Second, RetryPeriod: 2 * time.Second,
		ReleaseOnCancel: true,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(held context.Context) {
				leading.Store(true)
				defer giveUp()
				defer close(ended)
				defer context.AfterFunc(held, stop)()
				work(working)
			},
			OnStoppedLeading: func() {},
		},
	})
	if err != nil {
		return err
	}
	defer context.AfterFunc(ctx, func() {
		finish()
		giveUp()
	})()
	elector.Run(lease)
	if ctx.Err() != nil {
		return nil
	}
	finish()
	return fmt.Errorf("the lead was lost")
}

// heldLock is a lease that is not let go while work done under it goes on. client-go
// frees a lease it failed to renew before it says that it is lost.
type heldLock struct {
	resourcelock.Interface
	// doubt goes off when the lease was not renewed for holdFor.
	doubt   *time.Timer
	holdFor time.Duration
	finish  func()
}

func (l *heldLock) Create(ctx context.Context, record resourcelock.LeaderElectionRecord) error {
	return l.held(time.Now(), l.Interface.Create(ctx, record))
}

func (l *heldLock) Update(ctx context.Context, record resourcelock.LeaderElectionRecord) error {
	if record.HolderIdentity == "" {
		l.finish()
		return l.Interface.Update(ctx, record)
	}
	return l.held(time.Now(), l.Interface.Update(ctx, record))
}

// held counts from when the renewal was asked for: others count from when it was
// stored, and the answer may be slow.
func (l *heldLock) held(asked time.Time, err error) error {
	if err == nil {
		l.doubt.Reset(l.holdFor - time.Since(asked))
	}
	return err
}
