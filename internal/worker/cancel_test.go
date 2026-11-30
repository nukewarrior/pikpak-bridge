package worker

import (
 "context"
 "errors"
 "net/http"
 "strings"
 "sync"
 "testing"
 "time"

 "github.com/nukewarrior/pikpak-bridge/internal/aria2"
 "github.com/nukewarrior/pikpak-bridge/internal/domain"
 "github.com/nukewarrior/pikpak-bridge/internal/pikpak"
 "github.com/nukewarrior/pikpak-bridge/internal/store"
)

type blockingSubmitProvider struct {
 fakeProvider
 started chan struct{}
 release chan struct{}
 cancelled []string
 deleted []string
 mu sync.Mutex
}

func (p *blockingSubmitProvider) SubmitOffline(ctx context.Context, _, _ string) (pikpak.OfflineTask, error) {
 close(p.started)
 select {
 case <-p.release:
  return pikpak.OfflineTask{ID: "remote-after-cancel", Status: pikpak.PhaseRunning, RootFileID: "root-after-cancel"}, nil
 case <-ctx.Done():
  return pikpak.OfflineTask{}, ctx.Err()
 }
}

func (p *blockingSubmitProvider) CancelOfflineTask(_ context.Context, _, id string) error {
 p.mu.Lock(); defer p.mu.Unlock()
 p.cancelled = append(p.cancelled, id)
 return nil
}
func (p *blockingSubmitProvider) DeletePermanently(_ context.Context, _, id string) error {
 p.mu.Lock(); defer p.mu.Unlock()
 p.deleted = append(p.deleted, id)
 return nil
}

func createCancellationTask(t *testing.T, db *store.SQLite, id string) {
 t.Helper()
 now := time.Now().UTC()
 task := domain.Task{
  ID:id, Source:"https://example.invalid/"+id, SourceType:"https",
  SourceKey:"url:"+id, TargetID:"movies",TargetName:"电影",
  Aria2InstanceID:"a1", DownloadDir:"/downloads/movies",
  Status:domain.TaskQueued, CreatedAt:now,UpdatedAt:now,
 }
 if err := db.CreateTask(context.Background(), task); err != nil { t.Fatal(err) }
}

func TestCancellationWaitsForInFlightPikPakSubmission(t *testing.T) {
 db, err := store.Open(t.TempDir()+"/cancel.db")
 if err != nil { t.Fatal(err) }
 defer db.Close()
 createCancellationTask(t, db, "inflight")
 p := &blockingSubmitProvider{
  started:make(chan struct{}), release:make(chan struct{}),
  fakeProvider:fakeProvider{
   snapshot:pikpak.AccountSnapshot{ID:"pp1",Name:"pp1",Enabled:true,Healthy:true,QuotaRemaining:3,StorageFree:100000000000,MaxJobs:2},
  },
 }
 locks := NewTaskLocks()
 w := New(db,p,Options{AccountIDs:[]string{"pp1"},Locks:locks,StatusInterval:time.Millisecond})
 canceller := NewCanceller(db,p,&fakeAria2{},CancelOptions{Locks:locks,RetryInterval:time.Millisecond})
 done := make(chan error,1)
 go func(){ done<-w.RunOnce(context.Background()) }()
 select {
 case <-p.started:
 case <-time.After(5*time.Second): t.Fatal("submission did not start")
 }
 pending,err := db.RequestCancel(context.Background(),"inflight")
 if err != nil { t.Fatal(err) }
 if pending.Status != domain.TaskCancelling || !pending.CancelPendingSubmission {
  t.Fatalf("cancellation did not track in-flight submission: %#v",pending)
 }
 cancelDone := make(chan error,1)
 go func(){ cancelDone <- canceller.RunOnce(context.Background()) }()
 select {
 case <-cancelDone: t.Fatal("cancellation must wait for in-flight external operation")
 case <-time.After(20*time.Millisecond):
 }
 close(p.release)
 select {
 case <-done:
 case <-time.After(5*time.Second):t.Fatal("submit worker blocked")
 }
 select {
 case <-cancelDone:
 case <-time.After(5*time.Second):t.Fatal("cancel worker blocked")
 }
 got,err:=db.GetTask(context.Background(),"inflight")
 if err!=nil {t.Fatal(err)}
 if got.Status!=domain.TaskCancelled || got.PikPakTaskID!="remote-after-cancel" {
  t.Fatalf("remote task was lost or not cancelled: %#v",got)
 }
 if len(p.cancelled)!=1 || p.cancelled[0]!="remote-after-cancel" || len(p.deleted)!=1 || p.deleted[0]!="root-after-cancel" {
  t.Fatalf("exact remote resources not cancelled: task=%v root=%v",p.cancelled,p.deleted)
 }
}

type flakyCancellationProvider struct {
 fakeProvider
 fails int
 attempts int
 deleted int
}
func (p *flakyCancellationProvider) CancelOfflineTask(context.Context,string,string) error {
 p.attempts++
 if p.fails>0 {p.fails--;return errors.New("temporary PikPak outage")}
 return nil
}
func (p *flakyCancellationProvider) DeletePermanently(context.Context,string,string) error {
 p.deleted++
 return nil
}

func TestCancellationRetriesAfterStoreRestart(t *testing.T) {
 filename:=t.TempDir()+"/restart.db"
 db,err:=store.Open(filename)
 if err!=nil {t.Fatal(err)}
 createCancellationTask(t,db,"restart")
 task,err:=db.GetTask(context.Background(),"restart")
 if err!=nil {t.Fatal(err)}
 task.Status=domain.TaskPikPakRunning
 task.PikPakAccountID="pp1"
 task.PikPakTaskID="remote-1"
 task.PikPakRootFileID="root-1"
 if err:=db.SaveTask(context.Background(),&task,"","");err!=nil {t.Fatal(err)}
 if _,err:=db.RequestCancel(context.Background(),"restart");err!=nil {t.Fatal(err)}
 p:=&flakyCancellationProvider{fails:1}
 first:=NewCanceller(db,p,&fakeAria2{},CancelOptions{RetryInterval:time.Millisecond})
 if err:=first.RunOnce(context.Background());err!=nil {t.Fatal(err)}
 waiting,err:=db.GetTask(context.Background(),"restart")
 if err!=nil {t.Fatal(err)}
 if waiting.Status!=domain.TaskCancelling || waiting.RetryCount!=1 || waiting.NextAttemptAt==nil {
  t.Fatalf("cleanup failure was not persisted: %#v",waiting)
 }
 if err:=db.Close();err!=nil {t.Fatal(err)}
 db,err=store.Open(filename)
 if err!=nil {t.Fatal(err)}
 defer db.Close()
 time.Sleep(5*time.Millisecond)
 restarted:=NewCanceller(db,p,&fakeAria2{},CancelOptions{RetryInterval:time.Millisecond})
 if err:=restarted.RunOnce(context.Background());err!=nil {t.Fatal(err)}
 completed,err:=db.GetTask(context.Background(),"restart")
 if err!=nil {t.Fatal(err)}
 if completed.Status!=domain.TaskCancelled || completed.CompletedAt==nil || p.attempts!=2 || p.deleted!=1 {
  t.Fatalf("restart did not resume exact cleanup: %#v, attempts=%d, deleted=%d",completed,p.attempts,p.deleted)
 }
}

func TestCancellationWithUnknownSubmissionNeverPretendsSuccess(t *testing.T) {
 db,err:=store.Open(t.TempDir()+"/unknown.db")
 if err!=nil {t.Fatal(err)}
 defer db.Close()
 createCancellationTask(t,db,"unknown")
 task,err:=db.GetTask(context.Background(),"unknown")
 if err!=nil {t.Fatal(err)}
 task.Status=domain.TaskPikPakSubmitting
 task.PikPakAccountID="pp1"
 if err:=db.SaveTask(context.Background(),&task,"","");err!=nil {t.Fatal(err)}
 if _,err:=db.RequestCancel(context.Background(),"unknown");err!=nil {t.Fatal(err)}
 c:=NewCanceller(db,&fakeProvider{},&fakeAria2{},CancelOptions{RetryInterval:time.Millisecond})
 if err:=c.RunOnce(context.Background());err!=nil {t.Fatal(err)}
 pending,err:=db.GetTask(context.Background(),"unknown")
 if err!=nil {t.Fatal(err)}
 if pending.Status!=domain.TaskCancelling || !pending.CancelPendingSubmission || !strings.Contains(pending.Error,"未知") {
  t.Fatalf("unknown remote task was incorrectly considered cleaned: %#v",pending)
 }
 if err:=db.RecordPikPakSubmission(context.Background(),"unknown","pp1","now-known","root-known");err!=nil {t.Fatal(err)}
 time.Sleep(5*time.Millisecond)
 if err:=c.RunOnce(context.Background());err!=nil {t.Fatal(err)}
 got,err:=db.GetTask(context.Background(),"unknown")
 if err!=nil {t.Fatal(err)}
 if got.Status!=domain.TaskCancelled {t.Fatalf("known remote task not cleaned: %#v",got)}
}

func TestAria2CancellationOnlyIgnoresGenuineMissingGID(t *testing.T) {
	gid := "1234567890abcdef"
	if aria2NotFound(errors.New("aria2 rpc http status 400 Bad Request"), gid) {
		t.Fatal("HTTP 400 alone does not mean the GID is gone")
	}
	if aria2NotFound(&aria2.RPCError{Code: 1, Message: "No URI available", HTTPStatus: http.StatusBadRequest}, gid) {
		t.Fatal("JSON-RPC error code 1 alone does not mean the GID is gone")
	}
	if aria2NotFound(&aria2.RPCError{Code: 1, Message: "Unauthorized", HTTPStatus: http.StatusUnauthorized}, gid) {
		t.Fatal("authentication errors must remain retryable")
	}
	if aria2NotFound(&aria2.RPCError{Code: 1, Message: "GID#other is not found", HTTPStatus: http.StatusBadRequest}, gid) {
		t.Fatal("a missing different GID must not satisfy this cleanup")
	}
	if aria2NotFound(&aria2.RPCError{Code: 1, Message: "GID#" + gid + " is not found", HTTPStatus: http.StatusInternalServerError}, gid) {
		t.Fatal("other HTTP failures must remain retryable")
	}
	if !aria2NotFound(&aria2.RPCError{Code: 1, Message: "GID#" + gid + " is not found", HTTPStatus: http.StatusBadRequest}, gid) {
		t.Fatal("an explicit missing-GID JSON-RPC error should be idempotent")
	}
}

func TestCancellationRetriesRootDeletion(t *testing.T) {
 db,err:=store.Open(t.TempDir()+"/root.db")
 if err!=nil {t.Fatal(err)}
 defer db.Close()
 createCancellationTask(t,db,"root-retry")
 task,err:=db.GetTask(context.Background(),"root-retry")
 if err!=nil {t.Fatal(err)}
 task.Status=domain.TaskPikPakRunning
 task.PikPakAccountID="pp1"
 task.PikPakTaskID="task-root"
 task.PikPakRootFileID="root-1"
 if err:=db.SaveTask(context.Background(),&task,"","");err!=nil {t.Fatal(err)}
 if _,err:=db.RequestCancel(context.Background(),task.ID);err!=nil {t.Fatal(err)}
 p:=&flakyRootDeleteProvider{fails:1}
 c:=NewCanceller(db,p,&fakeAria2{},CancelOptions{RetryInterval:time.Millisecond})
 if err:=c.RunOnce(context.Background());err!=nil {t.Fatal(err)}
 waiting,err:=db.GetTask(context.Background(),task.ID)
 if err!=nil {t.Fatal(err)}
 if waiting.Status!=domain.TaskCancelling || waiting.RetryCount!=1 {
  t.Fatalf("root deletion failure must remain pending: %#v",waiting)
 }
 time.Sleep(5*time.Millisecond)
 if err:=c.RunOnce(context.Background());err!=nil {t.Fatal(err)}
 done,err:=db.GetTask(context.Background(),task.ID)
 if err!=nil {t.Fatal(err)}
 if done.Status!=domain.TaskCancelled || p.calls!=2 { t.Fatalf("root deletion not retried: %#v, calls=%d",done,p.calls) }
}

type flakyRootDeleteProvider struct {
 fakeProvider
 fails int
 calls int
}

func (p *flakyRootDeleteProvider) DeletePermanently(context.Context,string,string) error {
 p.calls++
 if p.fails>0 {p.fails--;return errors.New("temporary root deletion error")}
 return nil
}

func TestCancellationRetriesAria2Failure(t *testing.T) {
 db,err:=store.Open(t.TempDir()+"/aria.db")
 if err!=nil {t.Fatal(err)}
 defer db.Close()
 createCancellationTask(t,db,"aria")
 task,err:=db.GetTask(context.Background(),"aria")
 if err!=nil {t.Fatal(err)}
 task.Status=domain.TaskAria2Downloading
 if err:=db.SaveTask(context.Background(),&task,"","");err!=nil {t.Fatal(err)}
 if err:=db.ReplaceRemoteFiles(context.Background(),"aria",[]domain.RemoteFile{{TaskID:"aria",PikPakFileID:"file",Name:"movie.mkv",RelativePath:"movie.mkv",Size:123}});err!=nil {t.Fatal(err)}
 if err:=db.EnsureDownloads(context.Background(),"aria","a1",func(string,string)string{return "1234567890abcdef"});err!=nil {t.Fatal(err)}
 if _,err:=db.RequestCancel(context.Background(),"aria");err!=nil {t.Fatal(err)}
 backend:=&fakeAria2{tellStatusErr:errors.New("aria2 temporarily offline")}
 c:=NewCanceller(db,&fakeProvider{},backend,CancelOptions{RetryInterval:time.Millisecond})
 if err:=c.RunOnce(context.Background());err!=nil {t.Fatal(err)}
 waiting,_:=db.GetTask(context.Background(),"aria")
 if waiting.Status!=domain.TaskCancelling {t.Fatalf("wanted retry, got %s",waiting.Status)}
 backend.tellStatusErr=nil
 backend.statusByGID=map[string]aria2.Status{"1234567890abcdef":{GID:"1234567890abcdef",Status:"active"}}
 time.Sleep(5*time.Millisecond)
 if err:=c.RunOnce(context.Background());err!=nil {t.Fatal(err)}
 got,_:=db.GetTask(context.Background(),"aria")
 if got.Status!=domain.TaskCancelled {t.Fatalf("wanted cancelled, got %s: %s",got.Status,got.Error)}
 if _,still:=backend.statusByGID["1234567890abcdef"];still {t.Fatal("aria2 task was not removed")}
}


func createReservedRetryDownload(t *testing.T, db *store.SQLite, id string) (string, string) {
	t.Helper()
	createCancellationTask(t, db, id)
	task, err := db.GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	task.Status = domain.TaskAria2Downloading
	task.PikPakAccountID = "pp1"
	task.PikPakTaskID = "remote-task-" + id
	task.PikPakRootFileID = "root-" + id
	if err := db.SaveTask(context.Background(), &task, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceRemoteFiles(context.Background(), id, []domain.RemoteFile{{
		TaskID: id, PikPakFileID: "file-" + id, Name: "movie.mkv",
		RelativePath: "movie.mkv", Size: 123,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureDownloads(context.Background(), id, "a1", func(string, string) string {
		return "0123456789abcdef"
	}); err != nil {
		t.Fatal(err)
	}
	downloads, err := db.ListDownloads(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(downloads) != 1 {
		t.Fatalf("expected one download, got %#v", downloads)
	}
	oldGID := downloads[0].Aria2GID
	nextGID := retryGID(oldGID)
	downloads[0].Aria2GID = nextGID
	downloads[0].Status = domain.DownloadPending
	downloads[0].NextAttemptAt = timePtr(time.Now().UTC().Add(time.Minute))
	if err := db.SaveDownload(context.Background(), &downloads[0]); err != nil {
		t.Fatal(err)
	}
	return oldGID, nextGID
}

type missingGIDAria2 struct {
	fakeAria2
	told        []string
	removeCalls []string
}

func (a *missingGIDAria2) TellStatus(_ context.Context, _ string, gid string) (aria2.Status, error) {
	a.told = append(a.told, gid)
	if status, ok := a.statusByGID[gid]; ok {
		return status, nil
	}
	return aria2.Status{}, &aria2.RPCError{
		Code: 1, Message: "GID#" + gid + " is not found", HTTPStatus: http.StatusBadRequest,
	}
}

func (a *missingGIDAria2) Remove(ctx context.Context, instanceID, gid string) error {
	a.removeCalls = append(a.removeCalls, gid)
	return a.fakeAria2.Remove(ctx, instanceID, gid)
}

func TestCancellationTreatsReservedRetryGIDAsAlreadyCleaned(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/reserved-gid.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	oldGID, nextGID := createReservedRetryDownload(t, db, "reserved-gid")
	backend := &missingGIDAria2{fakeAria2: fakeAria2{
		statusByGID: map[string]aria2.Status{
			oldGID: {GID: oldGID, Status: "error", CompletedLength: "0"},
		},
	}}
	provider := &flakyCancellationProvider{}
	if _, err := db.RequestCancel(context.Background(), "reserved-gid"); err != nil {
		t.Fatal(err)
	}
	canceller := NewCanceller(db, provider, backend, CancelOptions{})
	if err := canceller.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	got, err := db.GetTask(context.Background(), "reserved-gid")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.TaskCancelled {
		t.Fatalf("reserved but unsubmitted GID left task in %s: %s", got.Status, got.Error)
	}
	if len(backend.told) != 1 || backend.told[0] != nextGID {
		t.Fatalf("cleanup should inspect the persisted next GID only, got %v", backend.told)
	}
	if len(backend.removeCalls) != 0 {
		t.Fatalf("missing GID should not trigger aria2.remove: %v", backend.removeCalls)
	}
	if status, ok := backend.statusByGID[oldGID]; !ok || status.Status != "error" {
		t.Fatalf("test setup lost the old failed GID: %#v", backend.statusByGID)
	}
	if provider.attempts != 1 || provider.deleted != 1 {
		t.Fatalf("cloud cleanup did not continue after missing GID: cancel=%d delete=%d", provider.attempts, provider.deleted)
	}
}

func TestCancellationResumesPersistedCancellingRetryGIDAfterRestart(t *testing.T) {
	filename := t.TempDir() + "/legacy-cancelling.db"
	db, err := store.Open(filename)
	if err != nil {
		t.Fatal(err)
	}
	oldGID, nextGID := createReservedRetryDownload(t, db, "legacy-cancelling")
	task, err := db.GetTask(context.Background(), "legacy-cancelling")
	if err != nil {
		t.Fatal(err)
	}
	task.Status = domain.TaskCancelling
	task.RetryCount = 9
	task.Error = "aria2 rpc http status 400 Bad Request"
	task.NextAttemptAt = nil
	if err := db.SaveTask(context.Background(), &task, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = store.Open(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	backend := &missingGIDAria2{fakeAria2: fakeAria2{
		statusByGID: map[string]aria2.Status{
			oldGID: {GID: oldGID, Status: "error", CompletedLength: "0"},
		},
	}}
	provider := &flakyCancellationProvider{}
	canceller := NewCanceller(db, provider, backend, CancelOptions{})
	if err := canceller.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	got, err := db.GetTask(context.Background(), "legacy-cancelling")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.TaskCancelled || got.CompletedAt == nil {
		t.Fatalf("persisted CANCELLING task was not recovered after restart: %#v", got)
	}
	if len(backend.told) != 1 || backend.told[0] != nextGID {
		t.Fatalf("restart cleanup inspected unexpected GIDs: %v", backend.told)
	}
	if provider.attempts != 1 || provider.deleted != 1 {
		t.Fatalf("restart did not continue cloud cleanup: cancel=%d delete=%d", provider.attempts, provider.deleted)
	}
}

type removeRaceAria2 struct {
	fakeAria2
	gid         string
	removeCalls int
}

func (a *removeRaceAria2) TellStatus(context.Context, string, string) (aria2.Status, error) {
	return aria2.Status{GID: a.gid, Status: "active"}, nil
}

func (a *removeRaceAria2) Remove(context.Context, string, string) error {
	a.removeCalls++
	return &aria2.RPCError{
		Code: 1, Message: "GID#" + a.gid + " is not found", HTTPStatus: http.StatusBadRequest,
	}
}

func TestStopAria2TreatsGIDRemovedBetweenTellStatusAndRemoveAsCleaned(t *testing.T) {
	gid := "1234567890abcdef"
	backend := &removeRaceAria2{gid: gid}
	canceller := NewCanceller(nil, nil, backend, CancelOptions{})
	if err := canceller.stopAria2(context.Background(), "a1", gid); err != nil {
		t.Fatalf("GID disappearing between tellStatus and remove should be idempotent: %v", err)
	}
	if backend.removeCalls != 1 {
		t.Fatalf("expected one remove attempt, got %d", backend.removeCalls)
	}
}

type blockingAria2Backend struct {
	fakeAria2
	started     chan struct{}
	release     chan struct{}
	startOnce   sync.Once
	removeCalls []string
}

func (b *blockingAria2Backend) TellStatus(_ context.Context, _ string, gid string) (aria2.Status, error) {
	if status, ok := b.statusByGID[gid]; ok {
		return status, nil
	}
	return aria2.Status{}, &aria2.RPCError{
		Code: 1, Message: "GID#" + gid + " is not found", HTTPStatus: http.StatusBadRequest,
	}
}

func (b *blockingAria2Backend) Add(ctx context.Context, instanceID, baseDir, uri, gid, relativePath string, overwrite bool) (string, error) {
	b.startOnce.Do(func() { close(b.started) })
	select {
	case <-b.release:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	addedGID, err := b.fakeAria2.Add(ctx, instanceID, baseDir, uri, gid, relativePath, overwrite)
	if err != nil {
		return "", err
	}
	if b.statusByGID == nil {
		b.statusByGID = make(map[string]aria2.Status)
	}
	b.statusByGID[addedGID] = aria2.Status{GID: addedGID, Status: "active"}
	return addedGID, nil
}

func (b *blockingAria2Backend) Remove(ctx context.Context, instanceID, gid string) error {
	b.removeCalls = append(b.removeCalls, gid)
	return b.fakeAria2.Remove(ctx, instanceID, gid)
}

func TestCancellationWaitsForRetrySubmissionAndStopsTheAcceptedDownload(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/retry-cancel-race.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	oldGID, nextGID := createReservedRetryDownload(t, db, "retry-cancel-race")
	downloads, err := db.ListDownloads(context.Background(), "retry-cancel-race")
	if err != nil {
		t.Fatal(err)
	}
	downloads[0].NextAttemptAt = nil
	if err := db.SaveDownload(context.Background(), &downloads[0]); err != nil {
		t.Fatal(err)
	}

	locks := NewTaskLocks()
	backend := &blockingAria2Backend{
		fakeAria2: fakeAria2{statusByGID: map[string]aria2.Status{
			oldGID: {GID: oldGID, Status: "error", CompletedLength: "0"},
		}},
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	provider := &flakyCancellationProvider{}
	ariaWorker := NewAria2(db, fakeURLProvider{}, backend, Aria2Options{
		Locks: locks, StatusInterval: time.Hour, RetryInterval: time.Hour,
	})
	canceller := NewCanceller(db, provider, backend, CancelOptions{Locks: locks})

	workerDone := make(chan struct{})
	go func() {
		_ = ariaWorker.RunOnce(context.Background())
		close(workerDone)
	}()
	select {
	case <-backend.started:
	case <-time.After(5 * time.Second):
		t.Fatal("retry submission did not reach aria2.addUri")
	}

	if _, err := db.RequestCancel(context.Background(), "retry-cancel-race"); err != nil {
		t.Fatal(err)
	}
	cancelDone := make(chan error, 1)
	go func() { cancelDone <- canceller.RunOnce(context.Background()) }()
	select {
	case err := <-cancelDone:
		t.Fatalf("cancellation passed the shared task lock before retry submission finished: %v", err)
	case <-time.After(20 * time.Millisecond):
	}

	close(backend.release)
	select {
	case <-workerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("aria2 worker did not finish after submission was released")
	}
	select {
	case err := <-cancelDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation did not resume after retry submission finished")
	}

	got, err := db.GetTask(context.Background(), "retry-cancel-race")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.TaskCancelled {
		t.Fatalf("task did not finish cancellation: %s (%s)", got.Status, got.Error)
	}
	if _, exists := backend.statusByGID[nextGID]; exists || backend.added[nextGID] {
		t.Fatalf("task was marked cancelled while aria2 download remained: status=%#v added=%#v", backend.statusByGID, backend.added)
	}
	if len(backend.removeCalls) != 1 || backend.removeCalls[0] != nextGID {
		t.Fatalf("accepted retry GID was not removed after cancellation: %v", backend.removeCalls)
	}
	if provider.attempts != 1 || provider.deleted != 1 {
		t.Fatalf("cloud cleanup did not complete after retry submission: cancel=%d delete=%d", provider.attempts, provider.deleted)
	}
}


func TestCancellationAfterAria2FailureBeforeRetrySubmission(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/failure-before-retry-cancel.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const taskID = "failure-before-retry-cancel"
	createCancellationTask(t, db, taskID)
	task, err := db.GetTask(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	task.Status = domain.TaskAria2Downloading
	task.PikPakAccountID = "pp1"
	task.PikPakTaskID = "remote-task-" + taskID
	task.PikPakRootFileID = "root-" + taskID
	if err := db.SaveTask(context.Background(), &task, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceRemoteFiles(context.Background(), taskID, []domain.RemoteFile{{
		TaskID: taskID, PikPakFileID: "file-" + taskID, Name: "movie.mkv",
		RelativePath: "movie.mkv", Size: 123,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureDownloads(context.Background(), taskID, "a1", func(string, string) string {
		return "0123456789abcdef"
	}); err != nil {
		t.Fatal(err)
	}
	downloads, err := db.ListDownloads(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	oldGID := downloads[0].Aria2GID
	downloads[0].Status = domain.DownloadSubmitted
	downloads[0].NextAttemptAt = timePtr(time.Now().UTC().Add(-time.Second))
	if err := db.SaveDownload(context.Background(), &downloads[0]); err != nil {
		t.Fatal(err)
	}

	backend := &missingGIDAria2{fakeAria2: fakeAria2{
		statusByGID: map[string]aria2.Status{
			oldGID: {
				GID: oldGID, Status: "error", TotalLength: "123", CompletedLength: "0",
				ErrorCode: "1", ErrorMessage: "No URI available",
			},
		},
	}}
	ariaWorker := NewAria2(db, fakeURLProvider{}, backend, Aria2Options{
		StatusInterval: time.Hour, RetryInterval: time.Hour, MaxRetry: 3,
	})
	if err := ariaWorker.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	downloads, err = db.ListDownloads(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	nextGID := retryGID(oldGID)
	if downloads[0].Aria2GID != nextGID || downloads[0].Status != domain.DownloadPending {
		t.Fatalf("aria2 failure did not persist the reserved retry GID: %#v", downloads[0])
	}
	if downloads[0].NextAttemptAt == nil || !downloads[0].NextAttemptAt.After(time.Now().UTC()) {
		t.Fatalf("retry was not deferred before cancellation: %#v", downloads[0].NextAttemptAt)
	}
	if backend.addCalls != 0 {
		t.Fatalf("retry GID was submitted before its scheduled time: %d add calls", backend.addCalls)
	}

	if _, err := db.RequestCancel(context.Background(), taskID); err != nil {
		t.Fatal(err)
	}
	provider := &flakyCancellationProvider{}
	canceller := NewCanceller(db, provider, backend, CancelOptions{})
	if err := canceller.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetTask(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.TaskCancelled {
		t.Fatalf("cancellation after retry reservation did not finish: %s (%s)", got.Status, got.Error)
	}
	if len(backend.told) != 2 || backend.told[0] != oldGID || backend.told[1] != nextGID {
		t.Fatalf("unexpected tellStatus sequence; want old then reserved next GID, got %v", backend.told)
	}
	if status, ok := backend.statusByGID[oldGID]; !ok || status.Status != "error" {
		t.Fatalf("old failed aria2 record should remain under existing history semantics: %#v", backend.statusByGID)
	}
	if provider.attempts != 1 || provider.deleted != 1 {
		t.Fatalf("cloud cleanup did not continue after missing retry GID: cancel=%d delete=%d", provider.attempts, provider.deleted)
	}
}
