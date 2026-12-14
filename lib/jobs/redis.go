package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"github.com/ldproxy/xtralink/lib/redisconn"
	"github.com/ldproxy/xtralink/model"
)

// maxRetries caps how often a failed PartialJob is re-queued before it is
// failed for good.
const maxRetries = 3

// RedisBackend implements Backend directly against Redis (RedisJSON module
// required). MemoryBackend is the only other implementation, and the two share
// nothing beyond the Backend interface itself.
type RedisBackend struct {
	client redis.UniversalClient

	// Redis key schema, namespaced under xtralink. Each key is scoped by
	// cluster (s. redisconn.Namespace), so only instances sharing the same
	// configuration - and thus the same cluster - share a queue.
	keyPriorities string
	keyQueue      string
	keyPartial    string
	keyJob        string
	keyTaken      string
	keyFailed     string
	keyFinalized  string
	// Sets of every Job id and every partial job type with a registered
	// priority, so that listing them needs no KEYS scan.
	keyJobIDs string
	keyTypes  string
	// Per exclusive slot (s. slotOf): the slot itself (the active Job's id,
	// or a promoter's placeholder) and its waiting list (Job ids, oldest
	// first); plus the set of every exclusive slot, so the sweep finds them
	// without a KEYS scan. Per exclusive kind: the run state.
	keySlot           string
	keyWaiting        string
	keyRunState       string
	keyExclusiveSlots string
	// Per kind: what its processors registered (s. RegisterKind).
	keyKinds     string
	keyKindNames string

	// Pub/sub channels behind Listen, scoped by cluster like the keys.
	channelWork   string
	channelCancel string
	channelJob    string

	jobListeners redisJobListeners

	// Logger receives debug/trace output about setup, cleanup, sequence
	// and followUps decisions. Defaults to a no-op logger.
	Logger zerolog.Logger
}

// NewRedisBackend works the queue of cluster through client, which a
// single node or a cluster client both serve (s. redisconn.Config). Close
// closes client.
//
// cluster scopes every key this backend uses, so only instances sharing the
// same configuration share a queue (s. RedisKeyPrefix).
func NewRedisBackend(client redis.UniversalClient, cluster string) *RedisBackend {
	prefix := RedisKeyPrefix(cluster)
	return &RedisBackend{
		client:            client,
		keyPriorities:     prefix + "priorities:",
		keyQueue:          prefix + "queue:",
		keyPartial:        prefix + "partial:",
		keyJob:            prefix + "job:",
		keyTaken:          prefix + "taken",
		keyFailed:         prefix + "failed",
		keyFinalized:      prefix + "finalized:",
		keyJobIDs:         prefix + "jobids",
		keyTypes:          prefix + "types",
		keySlot:           prefix + "slot:",
		keyWaiting:        prefix + "waiting:",
		keyRunState:       prefix + "state:",
		keyExclusiveSlots: prefix + "exclusive",
		keyKinds:          prefix + "kinds:",
		keyKindNames:      prefix + "kinds",
		channelWork:       prefix + "events:work",
		channelCancel:     prefix + "events:cancel",
		channelJob:        prefix + "events:job",
		Logger:            zerolog.Nop(),
	}
}

// RedisKeyPrefix starts every key and channel of cluster's queue.
func RedisKeyPrefix(cluster string) string {
	return redisconn.Namespace(cluster) + "jobs:"
}

// RedisChannels are the pub/sub channels of cluster's queue.
func RedisChannels(cluster string) []string {
	prefix := RedisKeyPrefix(cluster)
	return []string{prefix + "events:work", prefix + "events:cancel", prefix + "events:job"}
}

func (b *RedisBackend) IsEnabled() bool {
	return true
}

func (b *RedisBackend) queueKey(partialJobType string, priority int) string {
	return b.keyQueue + partialJobType + ":" + strconv.Itoa(priority)
}

// go-redis/v9 ships typed methods for the RedisJSON module (JSONSet,
// JSONGet, JSONDel, JSONNumIncrBy, ...) - these thin wrappers just fix the
// path convention ("$" for whole-document ops) used throughout this file,
// no raw command dispatch via Do() is needed.
func (b *RedisBackend) jsonSet(ctx context.Context, key, path string, value any) error {
	return b.client.JSONSet(ctx, key, path, value).Err()
}

// jsonGet reads the document at $ and unmarshals it into out. It returns
// (false, nil) if the key does not exist.
func (b *RedisBackend) jsonGet(ctx context.Context, key string, out any) (bool, error) {
	return jsonGetFrom(ctx, b.client, key, out)
}

// jsonReader is the one command jsonGetFrom needs, satisfied by the client
// and by a WATCH transaction alike.
type jsonReader interface {
	JSONGet(ctx context.Context, key string, paths ...string) *redis.JSONCmd
}

func jsonGetFrom(ctx context.Context, reader jsonReader, key string, out any) (bool, error) {
	res, err := reader.JSONGet(ctx, key, "$").Result()
	if err != nil {
		if err == redis.Nil {
			return false, nil
		}
		return false, err
	}

	var wrapped []json.RawMessage
	if err := json.Unmarshal([]byte(res), &wrapped); err != nil {
		return false, err
	}
	if len(wrapped) == 0 {
		return false, nil
	}
	if err := json.Unmarshal(wrapped[0], out); err != nil {
		return false, err
	}
	return true, nil
}

func (b *RedisBackend) jsonNumIncrBy(ctx context.Context, key, path string, delta int) error {
	return b.client.JSONNumIncrBy(ctx, key, path, float64(delta)).Err()
}

func (b *RedisBackend) jsonDel(ctx context.Context, key string) error {
	return b.client.JSONDel(ctx, key, "$").Err()
}

func (b *RedisBackend) registerPriority(ctx context.Context, partialJobType string, priority int) error {
	_, err := b.client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.ZAdd(ctx, b.keyPriorities+partialJobType, redis.Z{
			Score:  float64(priority),
			Member: strconv.Itoa(priority),
		})
		pipe.SAdd(ctx, b.keyTypes, partialJobType)
		return nil
	})
	return err
}

func (b *RedisBackend) priorities(ctx context.Context, partialJobType string) ([]int, error) {
	vals, err := b.client.ZRevRange(ctx, b.keyPriorities+partialJobType, 0, -1).Result()
	if err != nil {
		return nil, err
	}
	result := make([]int, 0, len(vals))
	for _, v := range vals {
		p, err := strconv.Atoi(v)
		if err != nil {
			continue
		}
		result = append(result, p)
	}
	return result, nil
}

func (b *RedisBackend) putPartialJob(ctx context.Context, partialJob *model.PartialJob) error {
	return b.jsonSet(ctx, b.keyPartial+partialJob.Id, "$", partialJob)
}

func (b *RedisBackend) getPartialJob(ctx context.Context, id string) (*model.PartialJob, error) {
	var partialJob model.PartialJob
	ok, err := b.jsonGet(ctx, b.keyPartial+id, &partialJob)
	if err != nil || !ok {
		return nil, err
	}
	return &partialJob, nil
}

// setStatus writes the Job's stored status field - it is derived from
// startedAt/finishedAt/errors, but stored rather than computed on read, so
// every write to one of those three has to be followed by one of these.
// model.Status is a named string type rather than a plain string, so
// go-redis JSON-encodes (and thus quotes) it instead of passing it through
// as raw JSON.
func (b *RedisBackend) setStatus(ctx context.Context, jobID string, status model.Status) error {
	return b.jsonSet(ctx, b.keyJob+jobID, "$.status", status)
}

// setPercent writes the stored progress.percent of the document at key (a
// Job or a PartialJob) - derived from current/total/startedAt, so every
// write to one of those has to be followed by one of these.
func (b *RedisBackend) setPercent(ctx context.Context, key string, percent int) error {
	return b.jsonSet(ctx, key, "$.progress.percent", percent)
}

// refreshJobPercent re-reads the Job and stores the percentage its
// current/total/startedAt now imply. The re-read is what makes this
// different from the PartialJob case: a Job's progress moves via atomic
// JSON.NUMINCRBY from any number of concurrent workers, so the caller's own
// delta says nothing about the resulting current/total - only the server
// knows them.
//
// Between that read and the write another worker may increment again, so
// the stored value can lag one update behind - it self-corrects on the next
// one, and finalizeIfDone writes the terminal 100 from its own read. Unlike
// status (where a stale write would mean claiming a failed Job succeeded),
// a percentage a few points behind is a display artifact, not a wrong
// outcome, so this is not worth serializing.
func (b *RedisBackend) refreshJobPercent(ctx context.Context, jobID string) error {
	job, err := b.getJob(ctx, jobID)
	if err != nil || job == nil {
		return err
	}
	return b.setPercent(ctx, b.keyJob+jobID, job.Percent())
}

func (b *RedisBackend) putJob(ctx context.Context, job *model.Job) error {
	_, err := b.client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.JSONSet(ctx, b.keyJob+job.Id, "$", job)
		pipe.SAdd(ctx, b.keyJobIDs, job.Id)
		return nil
	})
	return err
}

func (b *RedisBackend) getJob(ctx context.Context, id string) (*model.Job, error) {
	var job model.Job
	ok, err := b.jsonGet(ctx, b.keyJob+id, &job)
	if err != nil || !ok {
		return nil, err
	}
	return &job, nil
}

func (b *RedisBackend) PushJob(job *model.Job) error {
	return b.PushJobListen(job, NoopJobListener{})
}

func (b *RedisBackend) PushJobListen(job *model.Job, onProgress JobListener) error {
	if err := prepareJob(b.Logger, job, b.GetKind, false); err != nil {
		return err
	}
	return b.pushJob(job, onProgress)
}

func (b *RedisBackend) pushJob(job *model.Job, onProgress JobListener) error {
	if onConflictOf(job) == model.OnConflictfail {
		return b.pushOrReject(job, onProgress)
	}
	ctx := context.Background()
	defer b.publishJobChanged(ctx, job.Id)

	if err := b.store(ctx, job, onProgress); err != nil {
		return err
	}
	if isExclusive(job) {
		return b.wait(ctx, job)
	}
	return b.start(job)
}

func (b *RedisBackend) store(ctx context.Context, job *model.Job, onProgress JobListener) error {
	if _, noop := onProgress.(NoopJobListener); !noop && onProgress != nil {
		b.watchJob(job.Id, onProgress)
	}
	if err := b.putJob(ctx, job); err != nil {
		return err
	}
	logJobPushed(b.Logger, job)
	return nil
}

// pushOrReject pushes a Job with onConflict fail: it runs at once if its
// slot is free and nobody waits for it, else it is stored already rejected
// (s. reject). It never joins the waiting list, so it claims the slot
// itself, as promote would, before the Job is even stored.
func (b *RedisBackend) pushOrReject(job *model.Job, onProgress JobListener) error {
	ctx := context.Background()
	slot := slotOf(job)
	if err := b.client.SAdd(ctx, b.keyExclusiveSlots, slot).Err(); err != nil {
		return err
	}
	placeholder := newPlaceholder()
	claimed, err := b.client.SetNX(ctx, b.keySlot+slot, placeholder, 0).Result()
	if err != nil {
		return err
	}
	if !claimed {
		holder, err := b.client.Get(ctx, b.keySlot+slot).Result()
		if err != nil && err != redis.Nil {
			return err
		}
		return b.pushRejected(job, heldError(job, holder), onProgress)
	}

	waiting, err := b.client.LLen(ctx, b.keyWaiting+slot).Result()
	if err != nil {
		return err
	}
	if waiting > 0 {
		if err := b.pushRejected(job, waitingJobsError(job), onProgress); err != nil {
			return err
		}
		if _, err := b.swapSlot(ctx, slot, placeholder, ""); err != nil {
			return err
		}
		return b.promote(ctx, slot)
	}

	defer b.publishJobChanged(ctx, job.Id)
	if err := b.store(ctx, job, onProgress); err != nil {
		return err
	}
	swapped, err := b.swapSlot(ctx, slot, placeholder, job.Id)
	if err != nil {
		return err
	}
	if !swapped {
		// The sweep took the placeholder for a dead promoter's, so the slot
		// may belong to another Job by now.
		return b.rejectStored(ctx, job.Id, heldError(job, ""))
	}
	logJobPromoted(b.Logger, job, 0)
	return b.start(job)
}

func (b *RedisBackend) pushRejected(job *model.Job, reason string, onProgress JobListener) error {
	ctx := context.Background()
	defer b.publishJobChanged(ctx, job.Id)
	reject(job, reason)
	if err := b.store(ctx, job, onProgress); err != nil {
		return err
	}
	logJobFinished(b.Logger, job, "exclusive job rejected")
	return nil
}

// rejectStored is reject for a Job stored before its slot turned out to be
// taken. Nothing of it was queued yet, so nothing else can be finishing it.
func (b *RedisBackend) rejectStored(ctx context.Context, jobID, reason string) error {
	defer b.publishJobChanged(ctx, jobID)
	job, err := b.getJob(ctx, jobID)
	if err != nil || job == nil {
		return err
	}
	reject(job, reason)
	if err := b.putJob(ctx, job); err != nil {
		return err
	}
	logJobFinished(b.Logger, job, "exclusive job rejected")
	return nil
}

// start queues what job runs first (s. Backend.PushJob).
func (b *RedisBackend) start(job *model.Job) error {
	if job.Setup != nil {
		return b.PushPartialJob(job.Setup, false)
	}
	return b.queuePartials(job)
}

// wait appends an exclusive Job to its slot's waiting list, then tries to
// promote it. It always goes through the list, even when the slot is free:
// promote is the only place that decides which Job runs (s. OnConflict).
func (b *RedisBackend) wait(ctx context.Context, job *model.Job) error {
	slot := slotOf(job)
	if _, err := b.client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.RPush(ctx, b.keyWaiting+slot, job.Id)
		pipe.SAdd(ctx, b.keyExclusiveSlots, slot)
		return nil
	}); err != nil {
		return err
	}
	return b.promote(ctx, slot)
}

// promote hands slot to a waiting Job, if the slot is free and a Job
// is waiting. Whoever sets the placeholder is the only promoter until it
// lets go, so choosing by onConflict races no other promoter, only pushes
// appending and cancels removing, and LREM settles those.
//
// The re-check after DEL closes the interleaving where a push appends
// while a promoter holds the placeholder with nothing popped: that push's
// own promote found the slot taken, so this loop is the only one left to
// see its Job.
//
// An error leaves the placeholder in place; the sweep frees it (s.
// ReleaseStaleSlots).
func (b *RedisBackend) promote(ctx context.Context, slot string) error {
	for {
		placeholder := newPlaceholder()
		claimed, err := b.client.SetNX(ctx, b.keySlot+slot, placeholder, 0).Result()
		if err != nil || !claimed {
			return err
		}

		job, err := b.popWaiting(ctx, slot)
		if err != nil {
			return err
		}
		if job != nil {
			return b.startPromoted(ctx, job, placeholder)
		}

		if _, err := b.swapSlot(ctx, slot, placeholder, ""); err != nil {
			return err
		}
		waiting, err := b.client.LLen(ctx, b.keyWaiting+slot).Result()
		if err != nil || waiting == 0 {
			return err
		}
	}
}

// popWaiting takes the Job to promote off slot's waiting list and
// dismisses the ones it supersedes, or returns nil if none is waiting. The
// policy is the newest waiting Job's, the latest word on how the kind
// wants to run. An id whose LREM removes nothing was cancelled meanwhile
// and is passed over.
func (b *RedisBackend) popWaiting(ctx context.Context, slot string) (*model.Job, error) {
	key := b.keyWaiting + slot
	for {
		waiting, err := b.client.LRange(ctx, key, 0, -1).Result()
		if err != nil || len(waiting) == 0 {
			return nil, err
		}
		newest, err := b.getJob(ctx, waiting[len(waiting)-1])
		if err != nil {
			return nil, err
		}
		chosenID, superseded := chooseWaiting(onConflictOf(newest), waiting)

		removed, err := b.client.LRem(ctx, key, 1, chosenID).Result()
		if err != nil {
			return nil, err
		}
		if removed == 0 {
			continue
		}
		chosen, err := b.getJob(ctx, chosenID)
		if err != nil {
			return nil, err
		}
		if chosen == nil {
			continue
		}

		for _, id := range superseded {
			removed, err := b.client.LRem(ctx, key, 1, id).Result()
			if err != nil {
				return nil, err
			}
			if removed == 0 {
				continue
			}
			if err := b.dismissWaiting(ctx, id, supersededError(chosenID)); err != nil {
				return nil, err
			}
		}
		logJobPromoted(b.Logger, chosen, len(superseded))
		return chosen, nil
	}
}

// startPromoted hands job the slot its promoter holds under placeholder,
// and starts it. If the sweep took the placeholder for a dead promoter's
// meanwhile, the slot may already belong to another Job, so job goes back
// to the end of the waiting list its policy picks from, for that Job's
// release to promote.
//
// A Cancel that lost the race for job's waiting entry may have dismissed
// it since popWaiting read it, so it is read again once it holds the slot:
// a dismissed Job is wound down instead of started, and one already
// settled lets the slot go, since its own release may have run before it
// held it.
func (b *RedisBackend) startPromoted(ctx context.Context, job *model.Job, placeholder string) error {
	slot := slotOf(job)
	swapped, err := b.swapSlot(ctx, slot, placeholder, job.Id)
	if err != nil {
		return err
	}
	if !swapped {
		if err := b.returnToWaiting(ctx, job); err != nil {
			return err
		}
		return b.promote(ctx, slot)
	}
	defer b.publishJobChanged(ctx, job.Id)

	fresh, err := b.getJob(ctx, job.Id)
	if err != nil {
		return err
	}
	switch {
	case fresh == nil || IsSettled(fresh):
		return b.release(ctx, slot, job.Id)
	case fresh.FinishedAt > 0:
		return nil // its cleanup settles it, and that releases the slot
	case fresh.Status == model.StatusDISMISSED:
		return b.finalizeIfDismissed(ctx, fresh)
	}

	if err := b.injectPrevious(ctx, fresh); err != nil {
		return err
	}
	return b.start(fresh)
}

func (b *RedisBackend) returnToWaiting(ctx context.Context, job *model.Job) error {
	key := b.keyWaiting + slotOf(job)
	if onConflictOf(job) == model.OnConflictskipWaiting {
		return b.client.RPush(ctx, key, job.Id).Err()
	}
	return b.client.LPush(ctx, key, job.Id).Err()
}

// injectPrevious writes the kind's run state into job's inputs, at
// promotion rather than at push, so a Job pushed while its predecessor
// runs sees that predecessor's outputs. Nobody else writes the inputs of a
// Job that has only just got its slot, so the whole map is replaced.
func (b *RedisBackend) injectPrevious(ctx context.Context, job *model.Job) error {
	if len(carriedOutputKeys(job)) == 0 {
		return nil
	}
	state, err := b.GetRunState(job.Kind)
	if err != nil || state == nil {
		return err
	}
	job.Inputs = withPrevious(job.Inputs, state)
	return b.jsonSet(ctx, b.keyJob+job.Id, "$.inputs", job.Inputs)
}

// dismissWaiting settles a Job that never held its slot. Nothing of it
// ever ran, so there is nothing to clean up either: its cleanup is
// dismissed with it. The finalize claim keeps it from racing anything
// else that might finish the Job.
func (b *RedisBackend) dismissWaiting(ctx context.Context, jobID, reason string) error {
	defer b.publishJobChanged(ctx, jobID)

	job, err := b.getJob(ctx, jobID)
	if err != nil || job == nil {
		return err
	}
	claimed, err := b.client.SetNX(ctx, b.keyFinalized+jobID, "1", 24*time.Hour).Result()
	if err != nil || !claimed {
		return err
	}

	if reason != "" {
		if err := b.mergeErrors(ctx, jobID, []string{reason}); err != nil {
			return err
		}
		job.Errors = append(job.Errors, reason)
	}
	now := nowMillis()
	fields := map[string]any{
		"$.status":     model.StatusDISMISSED,
		"$.finishedAt": now,
		"$.updatedAt":  now,
	}
	if job.Cleanup != nil {
		fields["$.cleanup.status"] = model.StatusDISMISSED
		fields["$.cleanup.finishedAt"] = now
	}
	if err := b.finish(ctx, jobID, fields); err != nil {
		return err
	}
	job.Status = model.StatusDISMISSED
	logJobFinished(b.Logger, job, "waiting job dismissed")
	return nil
}

// onSettled is where a Job's end of life is handled, called from every
// point that settles one. In order: an exclusive Job's run state, so the
// Job promoted next already sees it; its slot; and the follow-ups, which
// may be exclusive Jobs waiting for that slot.
//
// followUps is false only for a failed cleanup, which never spawned them;
// every other refusal is pushFollowUps' own.
func (b *RedisBackend) onSettled(ctx context.Context, jobID string, followUps bool) error {
	job, err := b.getJob(ctx, jobID)
	if err != nil || job == nil {
		return err
	}

	if isExclusive(job) {
		if job.Status == model.StatusSUCCESSFUL && len(carriedOutputKeys(job)) > 0 {
			if err := b.jsonSet(ctx, b.keyRunState+job.Kind, "$", newRunState(job)); err != nil {
				return err
			}
		}
		if err := b.release(ctx, slotOf(job), jobID); err != nil {
			return err
		}
	}

	if !followUps {
		return nil
	}
	return b.pushFollowUps(job)
}

// release frees slot if jobID holds it, and promotes the next Job.
func (b *RedisBackend) release(ctx context.Context, slot, jobID string) error {
	released, err := b.swapSlot(ctx, slot, jobID, "")
	if err != nil || !released {
		return err
	}
	return b.promote(ctx, slot)
}

// swapSlot replaces slot with next, or deletes it if next is empty,
// but only while holder holds it, and reports whether it did. Every change
// to a held slot goes through here: whoever read the holder earlier, a
// release, the sweep or a promoter, may find another holder there by now,
// and overwriting or deleting that one's slot would start a second Job.
// WATCH makes the comparison and the change one step.
func (b *RedisBackend) swapSlot(ctx context.Context, slot, holder, next string) (bool, error) {
	key := b.keySlot + slot
	var swapped bool
	swapIfHeld := func(tx *redis.Tx) error {
		swapped = false
		current, err := tx.Get(ctx, key).Result()
		if err == redis.Nil || (err == nil && current != holder) {
			return nil
		}
		if err != nil {
			return err
		}
		_, err = tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
			if next == "" {
				pipe.Del(ctx, key)
			} else {
				pipe.Set(ctx, key, next, 0)
			}
			return nil
		})
		swapped = err == nil
		return err
	}

	for range 10 {
		err := b.client.Watch(ctx, swapIfHeld, key)
		if err == redis.TxFailedErr {
			continue
		}
		return swapped, err
	}
	return false, fmt.Errorf("changing exclusive slot %s: too much contention", slot)
}

func (b *RedisBackend) GetRunState(kind string) (*model.RunState, error) {
	var state model.RunState
	ok, err := b.jsonGet(context.Background(), b.keyRunState+kind, &state)
	if err != nil || !ok {
		return nil, err
	}
	return &state, nil
}

func (b *RedisBackend) ResetRunState(kind string) error {
	return b.client.Del(context.Background(), b.keyRunState+kind).Err()
}

func (b *RedisBackend) RegisterKind(kind string, defaults KindDefaults) error {
	ctx := context.Background()
	previous, err := b.GetKind(kind)
	if err != nil {
		return err
	}
	warnIfKindRedefined(b.Logger, kind, previous, &defaults)

	encoded, err := json.Marshal(defaults)
	if err != nil {
		return err
	}
	_, err = b.client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.Set(ctx, b.keyKinds+kind, encoded, 0)
		pipe.SAdd(ctx, b.keyKindNames, kind)
		return nil
	})
	return err
}

func (b *RedisBackend) GetKinds() (map[string]*KindDefaults, error) {
	names, err := b.client.SMembers(context.Background(), b.keyKindNames).Result()
	if err != nil {
		return nil, err
	}
	kinds := make(map[string]*KindDefaults, len(names))
	for _, kind := range names {
		defaults, err := b.GetKind(kind)
		if err != nil {
			return nil, err
		}
		if defaults != nil {
			kinds[kind] = defaults
		}
	}
	return kinds, nil
}

func (b *RedisBackend) GetKind(kind string) (*KindDefaults, error) {
	encoded, err := b.client.Get(context.Background(), b.keyKinds+kind).Bytes()
	if err == redis.Nil {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var defaults KindDefaults
	if err := json.Unmarshal(encoded, &defaults); err != nil {
		return nil, fmt.Errorf("decoding registered defaults of %s: %w", kind, err)
	}
	return &defaults, nil
}

// ReleaseStaleSlots (s. Backend.ReleaseStaleSlots) promotes every slot,
// not only those it freed: a crash between appending to the waiting list
// and promoting leaves a free slot with Jobs waiting.
func (b *RedisBackend) ReleaseStaleSlots(interval time.Duration) error {
	ctx := context.Background()
	slots, err := b.client.SMembers(ctx, b.keyExclusiveSlots).Result()
	if err != nil {
		return err
	}
	for _, slot := range slots {
		if err := b.releaseIfStale(ctx, slot, interval); err != nil {
			return err
		}
		if err := b.promote(ctx, slot); err != nil {
			return err
		}
	}
	return nil
}

// releaseIfStale frees slot if its holder is stale.
func (b *RedisBackend) releaseIfStale(ctx context.Context, slot string, interval time.Duration) error {
	holder, err := b.client.Get(ctx, b.keySlot+slot).Result()
	if err == redis.Nil {
		return nil
	}
	if err != nil {
		return err
	}

	var job *model.Job
	if !strings.HasPrefix(holder, placeholderPrefix) {
		if job, err = b.getJob(ctx, holder); err != nil {
			return err
		}
	}
	if !staleHolder(holder, job, interval) {
		return nil
	}

	released, err := b.swapSlot(ctx, slot, holder, "")
	if released {
		logStaleSlotReleased(b.Logger, slot, holder)
	}
	return err
}

// queuePartials queues the PartialJobs job.Partials names, the Job's total
// grown by their count up front (s. newPartialJobs).
//
// It runs exactly once per Job, from PushJob or from the one Done that
// removed the setup PartialJob from the taken list, so the read-modify-write
// in registerSequence has no concurrent writer to race. The commands are not
// one transaction, though: a crash halfway leaves the Job with fewer parts
// queued than its total counts, and it waits until its TTL - the same
// exposure the separate pushes of a Job and its setup always had.
func (b *RedisBackend) queuePartials(job *model.Job) error {
	partialJobs := newPartialJobs(job)
	if len(partialJobs) == 0 {
		return nil
	}

	if err := b.InitJob(job.Id, len(partialJobs), nil); err != nil {
		return err
	}
	for _, partialJob := range partialJobs {
		if err := b.PushPartialJob(partialJob, false); err != nil {
			return err
		}
	}
	return nil
}

// PushPartialJob with untake re-queues a taken PartialJob, and only the take
// the caller saw (s. sameTake): the caller's copy may be stale (an orphan
// sweep, an on-hold retry, a host re-push), and by the time it arrives the
// PartialJob may have finished, or been re-queued by someone else and taken
// again. WATCH on the PartialJob's document makes the check and the removal
// from the taken list one step, since every Take, Done and heartbeat
// rewrites or deletes that document.
func (b *RedisBackend) PushPartialJob(partialJob *model.PartialJob, untake bool) error {
	ctx := context.Background()
	if !untake {
		return b.enqueue(ctx, partialJob, false)
	}

	key := b.keyPartial + partialJob.Id
	var stored *model.PartialJob
	untakeIfSameTake := func(tx *redis.Tx) error {
		var current model.PartialJob
		found, err := jsonGetFrom(ctx, tx, key, &current)
		if err != nil || !found || !sameTake(&current, partialJob) {
			return err
		}
		var removed *redis.IntCmd
		if _, err := tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
			removed = pipe.LRem(ctx, b.keyTaken, 1, partialJob.Id)
			return nil
		}); err != nil {
			return err
		}
		if removed.Val() > 0 {
			stored = &current
		}
		return nil
	}

	for range 10 {
		err := b.client.Watch(ctx, untakeIfSameTake, key)
		if err == redis.TxFailedErr {
			continue
		}
		if err != nil {
			return err
		}
		if stored == nil {
			logStaleRequeue(b.Logger, partialJob.Id)
			return nil
		}
		// The stored copy, not the caller's: it carries the progress
		// reported since the caller read it.
		return b.enqueue(ctx, stored, true)
	}
	return fmt.Errorf("re-queueing partial job %s: too much contention", partialJob.Id)
}

// enqueue stores partialJob and puts it into its queue. A requeue goes to
// the front of the line and keeps the Sequence slot it registered at its
// original push.
func (b *RedisBackend) enqueue(ctx context.Context, partialJob *model.PartialJob, requeue bool) error {
	queue := b.queueKey(partialJob.Kind, partialJob.Priority)

	if !requeue && partialJob.PartOf != "" {
		if err := b.registerSequence(ctx, partialJob); err != nil {
			return err
		}
	}

	if err := b.registerPriority(ctx, partialJob.Kind, partialJob.Priority); err != nil {
		return err
	}
	if err := b.putPartialJob(ctx, partialJob); err != nil {
		return err
	}

	if requeue {
		if err := b.client.RPush(ctx, queue, partialJob.Id).Err(); err != nil {
			return err
		}
	} else if err := b.client.LPush(ctx, queue, partialJob.Id).Err(); err != nil {
		return err
	}

	b.publish(ctx, b.channelWork, partialJob.Kind)
	return nil
}

// Take scans partialJobType's queue, highest priority first, for the first
// PartialJob whose sequence gate is currently open (s. sequenceReady) -
// almost always just the very next one, unless its parent Job has
// Parallel=false and it isn't its Sequence's turn yet, in which case it is
// skipped in favor of a later (but eligible) one.
func (b *RedisBackend) Take(partialJobType, executor string) (*model.PartialJob, error) {
	ctx := context.Background()

	priorities, err := b.priorities(ctx, partialJobType)
	if err != nil {
		return nil, err
	}

	for _, p := range priorities {
		queue := b.queueKey(partialJobType, p)
		partialJob, err := b.takeEligibleFromQueue(ctx, queue, executor)
		if err != nil {
			return nil, err
		}
		if partialJob != nil {
			return partialJob, nil
		}
	}

	return nil, nil
}

// takeEligibleFromQueue scans queue in pop order (tail first, the order
// LMove RIGHT used before this method existed) for the first PartialJob
// that is currently eligible (s. sequenceReady), claims it via LREM, and
// returns nil if nothing in queue is eligible right now - not necessarily
// because the queue is empty, but because everything left is waiting its
// turn. LRANGE-then-LREM (rather than the single atomic LMove this
// replaces) leaves a narrow window where a concurrent Take() could claim
// the same id first; LREM reporting 0 removed detects that and simply
// re-scans.
func (b *RedisBackend) takeEligibleFromQueue(ctx context.Context, queue, executor string) (*model.PartialJob, error) {
	for {
		ids, err := b.client.LRange(ctx, queue, 0, -1).Result()
		if err != nil {
			return nil, err
		}

		claimedID := ""
		for i := len(ids) - 1; i >= 0; i-- {
			partialJob, err := b.getPartialJob(ctx, ids[i])
			if err != nil {
				return nil, err
			}
			if partialJob == nil {
				continue
			}
			ready, err := b.sequenceReady(ctx, partialJob)
			if err != nil {
				return nil, err
			}
			if ready {
				claimedID = ids[i]
				break
			}
		}
		if claimedID == "" {
			return nil, nil
		}

		n, err := b.client.LRem(ctx, queue, 1, claimedID).Result()
		if err != nil {
			return nil, err
		}
		if n == 0 {
			continue // someone else claimed it between LRange and LRem - rescan
		}
		if err := b.client.LPush(ctx, b.keyTaken, claimedID).Err(); err != nil {
			return nil, err
		}

		partialJob, err := b.getPartialJob(ctx, claimedID)
		if err != nil || partialJob == nil {
			return nil, err
		}
		now := nowMillis()
		partialJob.Executor = executor
		partialJob.StartedAt = now
		partialJob.UpdatedAt = now
		partialJob.BaseJob.Status = partialJob.GetStatus()
		partialJob.Progress.Percent = partialJob.Percent()
		if err := b.putPartialJob(ctx, partialJob); err != nil {
			return nil, err
		}
		return partialJob, nil
	}
}

// sequenceReady reports whether partialJob may run right now: always true
// for a standalone PartialJob (no parent Job) or one whose parent Job has
// Parallel=true (the default, plain sharding - no ordering constraint);
// otherwise only once its parent's CurrentSequence has reached its own
// Sequence.
func (b *RedisBackend) sequenceReady(ctx context.Context, partialJob *model.PartialJob) (bool, error) {
	if partialJob.PartOf == "" {
		return true, nil
	}
	job, err := b.getJob(ctx, partialJob.PartOf)
	if err != nil {
		return false, err
	}
	if job == nil || job.Sequence == nil || isSetupOrCleanup(job, partialJob.Id) {
		return true, nil
	}
	ready := partialJob.Sequence != nil && *partialJob.Sequence == job.Sequence.Current
	if !ready {
		logSequenceGated(b.Logger, job, partialJob)
	}
	return ready, nil
}

// Done removes partialJobID from the taken list, runs the setup/cleanup/
// followUps decision if the PartialJob belongs to a Job (onPartialJobDone),
// and discards the PartialJob's document - the finished PartialJob state
// itself is not persisted, matching JobQueueBackendRedis.doneJob.
func (b *RedisBackend) Done(partialJobID string) error {
	ctx := context.Background()

	n, err := b.client.LRem(ctx, b.keyTaken, 1, partialJobID).Result()
	if err != nil {
		return err
	}
	if n == 0 {
		return nil
	}

	partialJob, err := b.getPartialJob(ctx, partialJobID)
	if err != nil {
		return err
	}
	if partialJob != nil && partialJob.PartOf != "" {
		defer b.publishJobChanged(ctx, partialJob.PartOf)
		if err := b.onPartialJobDone(ctx, partialJob); err != nil {
			return err
		}
	}

	return b.jsonDel(ctx, b.keyPartial+partialJobID)
}

// onPartialJobDone runs the setup/cleanup/followUps decision: a finishing
// setup PartialJob syncs its embedded snapshot and queues the Job's Partials,
// which waited for it; a finishing cleanup PartialJob syncs its snapshot and
// pushes followUps; any other PartialJob finishing hands off to
// finalizeIfDone.
//
// partialJob.Errors is deliberately NOT merged into the Job here: Error(...,
// retry=true) appends a message on every retry attempt, so a PartialJob that
// fails twice and then succeeds still carries those messages - merging them
// here would mark the Job failed despite every PartialJob having succeeded.
// Only a PartialJob's permanent failure (onPartialJobPermanentlyFailed)
// should surface errors on the Job.
func (b *RedisBackend) onPartialJobDone(ctx context.Context, partialJob *model.PartialJob) error {
	job, err := b.getJob(ctx, partialJob.PartOf)
	if err != nil || job == nil {
		return err
	}

	if job.Setup != nil && job.Setup.Id == partialJob.Id {
		b.Logger.Debug().Str("job", job.Id).Str("partialJob", partialJob.Id).Msg("setup finished")
		if err := b.syncEmbeddedPartialJob(ctx, job.Id, "setup", partialJob); err != nil {
			return err
		}
		// A Job cancelled while its setup ran has no parts left to wait
		// for, so this is the last chance to wind it down.
		if job.Status == model.StatusDISMISSED {
			return b.finalizeIfDismissed(ctx, job)
		}
		return b.queuePartials(job)
	}
	if job.Cleanup != nil && job.Cleanup.Id == partialJob.Id {
		b.Logger.Debug().Str("job", job.Id).Str("partialJob", partialJob.Id).Msg("cleanup finished")
		if err := b.syncEmbeddedPartialJob(ctx, job.Id, "cleanup", partialJob); err != nil {
			return err
		}
		return b.onSettled(ctx, job.Id, true)
	}

	if err := b.jsonSet(ctx, b.keyJob+job.Id, "$.updatedAt", nowMillis()); err != nil {
		return err
	}
	if job.Sequence != nil {
		if err := b.advanceSequence(ctx, job.Id); err != nil {
			return err
		}
	}

	if job.Status == model.StatusDISMISSED {
		return b.finalizeIfDismissed(ctx, job)
	}
	return b.finalizeIfDone(ctx, job)
}

// syncEmbeddedPartialJob patches the Job's embedded setup/cleanup snapshot
// with the just-finished PartialJob's final state, since Done() deletes the
// standalone PartialJob document (matching JobQueueBackendRedis.doneJob) -
// without this, the embedded copy would stay frozen at its initial state
// forever.
func (b *RedisBackend) syncEmbeddedPartialJob(ctx context.Context, jobID, field string, partialJob *model.PartialJob) error {
	done := *partialJob
	done.UpdatedAt = nowMillis()
	if done.FinishedAt <= 0 {
		done.FinishedAt = done.UpdatedAt
	}
	done.BaseJob.Status = done.GetStatus()
	return b.jsonSet(ctx, b.keyJob+jobID, "$."+field, done)
}

// onPartialJobPermanentlyFailed handles a PartialJob that Error() gave up
// retrying on. Without this a permanently failed PartialJob's Job would hang
// forever (current can never reach total) - its unfinished share
// (total-current) is subtracted from the Job's total instead.
//
// A failed Setup PartialJob never created any PartialJobs, so isDone() can
// never trigger either - forceFail() ends the Job as failed directly. A
// failed Cleanup PartialJob means the Job is already finished; its error
// just needs merging so Status() reports failed instead of successful.
func (b *RedisBackend) onPartialJobPermanentlyFailed(ctx context.Context, partialJob *model.PartialJob) error {
	job, err := b.getJob(ctx, partialJob.PartOf)
	if err != nil || job == nil {
		return err
	}
	if job.Setup != nil && job.Setup.Id == partialJob.Id {
		b.Logger.Debug().Str("job", job.Id).Str("partialJob", partialJob.Id).Strs("errors", partialJob.Errors).Msg("setup failed")
		if err := b.syncEmbeddedPartialJob(ctx, job.Id, "setup", partialJob); err != nil {
			return err
		}
		// No PartialJobs exist to trigger finalizeIfDone's isDone() check,
		// so force the Job to a failed end state directly.
		return b.forceFail(ctx, job, partialJob.Errors)
	}
	if job.Cleanup != nil && job.Cleanup.Id == partialJob.Id {
		b.Logger.Debug().Str("job", job.Id).Str("partialJob", partialJob.Id).Strs("errors", partialJob.Errors).Msg("cleanup failed")
		// Job is already finished; just surface the error so its status
		// reports failed instead of successful. Nothing else can be writing
		// the status at this point (finalization is long done, and there is
		// only ever one cleanup PartialJob), so recomputing it from the Job
		// as read above plus the errors just merged is safe.
		if err := b.mergeErrors(ctx, job.Id, partialJob.Errors); err != nil {
			return err
		}
		job.Errors = append(job.Errors, partialJob.Errors...)
		if err := b.setStatus(ctx, job.Id, job.GetStatus()); err != nil {
			return err
		}
		// Last, because a finished cleanup is what tells a progress
		// listener the Job is settled (s. jobSettled).
		if err := b.syncEmbeddedPartialJob(ctx, job.Id, "cleanup", partialJob); err != nil {
			return err
		}
		return b.onSettled(ctx, job.Id, false)
	}

	// A sequenced Job is a pipeline: every later part was written assuming
	// the earlier ones ran, so a permanent failure stops it rather than
	// opening the next slot. -1 is the same "no slot is open" value
	// advanceSequence uses once a sequence runs out, so every PartialJob
	// still queued stays gated forever and none of them can be taken. The
	// Job itself ends failed here and now (forceFail merges the errors), with
	// its progress short of total - which is the truth about work that never
	// happened.
	//
	// An unsequenced Job is a fan-out instead, where the parts are
	// independent, so there one failure does not stop the others.
	if job.Sequence != nil {
		logSequenceStopped(b.Logger, job, partialJob)
		if err := b.jsonSet(ctx, b.keyJob+job.Id, "$.sequence.current", -1); err != nil {
			return err
		}
		return b.forceFail(ctx, job, partialJob.Errors)
	}

	// The errors are merged BEFORE the progress bump that may complete the
	// Job, and that order is what keeps the stored status correct without
	// locking: whichever concurrent permanent failure ends up being the one
	// that finalizes reads the Job after its own increment, and every other
	// failure appended its errors before its own increment - so the Job the
	// finalizer reads is guaranteed to already carry all of them (s.
	// finalizeIfDone). Merging after the increment would leave a window where
	// the finalizer sees "done, no errors" and stores SUCCESSFUL.
	if err := b.mergeErrors(ctx, job.Id, partialJob.Errors); err != nil {
		return err
	}
	remaining := (partialJob.Progress.Total - partialJob.Progress.Current)
	if err := b.jsonNumIncrBy(ctx, b.keyJob+job.Id, "$.progress.current", remaining); err != nil {
		return err
	}
	if err := b.jsonSet(ctx, b.keyJob+job.Id, "$.updatedAt", nowMillis()); err != nil {
		return err
	}
	if err := b.refreshJobPercent(ctx, job.Id); err != nil {
		return err
	}

	if job.Status == model.StatusDISMISSED {
		return b.finalizeIfDismissed(ctx, job)
	}
	return b.finalizeIfDone(ctx, job)
}

// mergeErrors appends to Job.errors via the atomic JSON.ARRAPPEND command, so
// concurrent permanent failures on different PartialJobs of the same Job can
// never lose an error message to a stale read, as a GET-then-SET
// read-modify-write could.
func (b *RedisBackend) mergeErrors(ctx context.Context, jobID string, errors []string) error {
	if len(errors) == 0 {
		return nil
	}
	values := make([]interface{}, len(errors))
	for i, e := range errors {
		encoded, err := json.Marshal(e)
		if err != nil {
			return err
		}
		values[i] = string(encoded)
	}
	return b.client.JSONArrAppend(ctx, b.keyJob+jobID, "$.errors", values...).Err()
}

// finalizeIfDone re-reads the Job (to see current/total after any
// concurrent atomic updates elsewhere) and, if every PartialJob is now
// accounted for, claims the right to finalize it via a Redis SETNX lock -
// if two PartialJobs finish at the same instant, only one wins and proceeds
// to set finishedAt and push cleanup/followUps; the other is a no-op. A
// plain "finishedAt <= 0" check in Go can't close this race, since both
// goroutines could observe "not yet finished" before either writes.
func (b *RedisBackend) finalizeIfDone(ctx context.Context, job *model.Job) error {
	fresh, err := b.getJob(ctx, job.Id)
	if err != nil || fresh == nil {
		return err
	}
	if !fresh.IsDone() || fresh.FinishedAt > 0 {
		return nil
	}

	claimed, err := b.client.SetNX(ctx, b.keyFinalized+job.Id, "1", 24*time.Hour).Result()
	if err != nil {
		return err
	}
	if !claimed {
		return nil
	}

	fresh.FinishedAt = nowMillis()
	// Status is derived from fresh - read above, i.e. after every
	// PartialJob of this Job was accounted for, and therefore after all of
	// their errors were merged (s. onPartialJobPermanentlyFailed). The
	// percentage is the terminal one (100, by definition of IsDone) from the
	// same read, so a finished Job does not keep whatever partial value the
	// last worker happened to store.
	if err := b.finish(ctx, job.Id, map[string]any{
		"$.finishedAt":       fresh.FinishedAt,
		"$.status":           fresh.GetStatus(),
		"$.progress.percent": fresh.Percent(),
	}); err != nil {
		return err
	}
	logJobFinished(b.Logger, fresh, "job finished")

	if job.Cleanup != nil {
		return b.PushPartialJob(job.Cleanup, false)
	}
	return b.onSettled(ctx, job.Id, true)
}

// forceFail marks a Job as finished-with-errors regardless of isDone() -
// for a permanently failed setup PartialJob, which means no others were
// ever created, and for a sequenced Job stopping at a failed part, which
// means the rest never will be. Uses the same keyFinalized SETNX claim as
// finalizeIfDone, both to stay consistent and so this can never race with
// (or duplicate) a normal finalization.
//
// A failed Job still runs its cleanup, exactly as a successful one does:
// undoing what a half-finished Job left behind is the case cleanup exists
// for, and the one where skipping it leaves the mess. Follow-ups are the
// opposite - they are further work predicated on this Job having produced
// something, so pushFollowUps declines them (s. its guard).
func (b *RedisBackend) forceFail(ctx context.Context, job *model.Job, errors []string) error {
	if err := b.mergeErrors(ctx, job.Id, errors); err != nil {
		return err
	}

	claimed, err := b.client.SetNX(ctx, b.keyFinalized+job.Id, "1", 24*time.Hour).Result()
	if err != nil {
		return err
	}
	if !claimed {
		return nil
	}

	job.Errors = append(job.Errors, errors...)
	job.FinishedAt = nowMillis()
	if err := b.finish(ctx, job.Id, map[string]any{
		"$.finishedAt": job.FinishedAt,
		"$.status":     job.GetStatus(),
	}); err != nil {
		return err
	}
	logJobFinished(b.Logger, job, "job force-failed")

	if job.Cleanup != nil {
		return b.PushPartialJob(job.Cleanup, false)
	}
	return b.onSettled(ctx, job.Id, true)
}

// pushFollowUps spawns the Job's follow-up Jobs. It declines for a
// cancelled Job, since spawning more work is the opposite of cancelling,
// and for a *sequenced* Job that failed: a pipeline that stopped at a
// failed part never produced the thing its follow-ups were written
// against. The same goes for a Job that failed before any of its work
// started, a failed setup being the usual case: StartJob only runs for the
// first non-setup PartialJob, so such a Job is never started. Cleanup is the
// opposite case and runs either way (s. forceFail).
//
// Known gap: an unsequenced Job spawns its follow-ups even when one of its
// parts failed. Its parts are independent, so most of the work did happen
// and a follow-up over what succeeded can be exactly what was wanted - but
// nothing here distinguishes that from a follow-up that needed all of it.
// A follow-up of a fan-out has to tolerate incomplete input, or the Job
// should be sequenced.
func (b *RedisBackend) pushFollowUps(job *model.Job) error {
	if job.Status == model.StatusDISMISSED {
		logFollowUpsSkipped(b.Logger, job, "job dismissed")
		return nil
	}
	if job.Sequence != nil && job.HasErrors() {
		logFollowUpsSkipped(b.Logger, job, "sequenced job failed")
		return nil
	}
	if job.HasErrors() && !job.IsStarted() {
		logFollowUpsSkipped(b.Logger, job, "job failed before any work started")
		return nil
	}
	logFollowUpsPushed(b.Logger, job)

	for _, followUp := range job.FollowUps {
		if err := prepareJob(b.Logger, &followUp, b.GetKind, true); err != nil {
			return err
		}
		if err := b.pushJob(&followUp, NoopJobListener{}); err != nil {
			return err
		}
	}
	return nil
}

// StartJob sets Job.startedAt to now.
func (b *RedisBackend) StartJob(jobID string) error {
	ctx := context.Background()
	defer b.publishJobChanged(ctx, jobID)
	key := b.keyJob + jobID

	// The status written is derived from the Job as read, so a Cancel
	// landing between the read and the write would be overwritten with
	// RUNNING and the dismissed Job would never finish. WATCH turns that
	// into a retry, which then reads DISMISSED and keeps it (s. GetStatus).
	start := func(tx *redis.Tx) error {
		var job model.Job
		found, err := jsonGetFrom(ctx, tx, key, &job)
		if err != nil || !found || job.FinishedAt > 0 {
			return err
		}
		job.StartedAt = nowMillis()
		_, err = tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
			pipe.JSONSet(ctx, key, "$.startedAt", job.StartedAt)
			pipe.JSONSet(ctx, key, "$.status", job.GetStatus())
			// Percent depends on startedAt too: a Job with no scope of its
			// own (total 0) counts as complete the moment it starts.
			pipe.JSONSet(ctx, key, "$.progress.percent", job.Percent())
			return nil
		})
		return err
	}

	for range 10 {
		if err := b.client.Watch(ctx, start, key); err != redis.TxFailedErr {
			return err
		}
	}
	return fmt.Errorf("starting job %s: too much contention", jobID)
}

// SetProgressDetails overwrites Job.progressDetails wholesale - the
// one-time, type-specific initial build done by a setup JobProcessor.
func (b *RedisBackend) SetProgressDetails(jobID string, details map[string]any) error {
	ctx := context.Background()
	defer b.publishJobChanged(ctx, jobID)
	return b.jsonSet(ctx, b.keyJob+jobID, "$.progress.details", details)
}

// SetOutput writes a single outputs entry, keyed by name.
func (b *RedisBackend) SetOutput(jobID, key string, value model.OutputValue) error {
	return b.jsonSet(context.Background(), b.keyJob+jobID, "$.outputs."+key, value)
}

func (b *RedisBackend) SetOutputs(jobID string, outputs map[string]any) error {
	return b.jsonSet(context.Background(), b.keyJob+jobID, "$.outputs", outputs)
}

func (b *RedisBackend) Error(partialJobID, message string, retry bool) error {
	ctx := context.Background()

	n, err := b.client.LRem(ctx, b.keyTaken, 1, partialJobID).Result()
	if err != nil {
		return err
	}
	if n == 0 {
		return nil
	}

	partialJob, err := b.getPartialJob(ctx, partialJobID)
	if err != nil {
		return err
	}
	if partialJob == nil {
		return nil
	}
	defer b.publishJobChanged(ctx, partialJob.PartOf)

	partialJob.Errors = append(partialJob.Errors, message)
	partialJob.UpdatedAt = nowMillis()
	partialJob.BaseJob.Status = partialJob.GetStatus()

	if retry && len(partialJob.Errors) <= maxRetries {
		logPartialJobRetry(b.Logger, partialJob, message)
		return b.enqueue(ctx, partialJob, true)
	}
	logPartialJobFailed(b.Logger, partialJob, message)

	if err := b.putPartialJob(ctx, partialJob); err != nil {
		return err
	}
	if err := b.client.RPush(ctx, b.keyFailed, partialJobID).Err(); err != nil {
		return err
	}

	if partialJob.PartOf != "" {
		return b.onPartialJobPermanentlyFailed(ctx, partialJob)
	}
	return nil
}

// Cancel dismisses a Job (s. Backend.Cancel).
func (b *RedisBackend) Cancel(jobID string) (bool, error) {
	ctx := context.Background()
	defer b.publishJobChanged(ctx, jobID)

	job, err := b.getJob(ctx, jobID)
	if err != nil || job == nil {
		return false, err
	}
	if job.FinishedAt > 0 || job.Status == model.StatusDISMISSED {
		return false, nil
	}

	if isExclusive(job) {
		removed, err := b.client.LRem(ctx, b.keyWaiting+slotOf(job), 1, jobID).Result()
		if err != nil {
			return false, err
		}
		if removed > 0 {
			b.publish(ctx, b.channelCancel, jobID)
			return true, b.dismissWaiting(ctx, jobID, "")
		}
	}

	if err := b.setStatus(ctx, jobID, model.StatusDISMISSED); err != nil {
		return false, err
	}
	b.publish(ctx, b.channelCancel, jobID)
	if err := b.jsonSet(ctx, b.keyJob+jobID, "$.updatedAt", nowMillis()); err != nil {
		return true, err
	}
	job.Status = model.StatusDISMISSED

	queued, _, err := b.livePartials(ctx, jobID)
	if err != nil {
		return true, err
	}
	b.Logger.Debug().Str("job", jobID).Int("droppedQueued", len(queued)).Msg("job cancelled")
	for _, id := range queued {
		if err := b.dropQueuedPartialJob(ctx, jobID, id); err != nil {
			return true, err
		}
	}

	return true, b.finalizeIfDismissed(ctx, job)
}

// livePartials reports which of jobID's PartialJobs are still waiting in a
// queue and which are currently taken. Permanently failed ones are in
// neither list, so they correctly do not count.
//
// Enumerating every queue means one LRANGE per (kind, priority). Only
// dismissed Jobs ever reach this, so the cost stays off every hot path.
func (b *RedisBackend) livePartials(ctx context.Context, jobID string) (queued []string, taken []string, err error) {
	partialJobTypes, err := b.client.SMembers(ctx, b.keyTypes).Result()
	if err != nil {
		return nil, nil, err
	}

	for _, partialJobType := range partialJobTypes {
		priorities, err := b.priorities(ctx, partialJobType)
		if err != nil {
			return nil, nil, err
		}
		for _, p := range priorities {
			ids, err := b.client.LRange(ctx, b.queueKey(partialJobType, p), 0, -1).Result()
			if err != nil {
				return nil, nil, err
			}
			for _, id := range ids {
				partOf, err := b.partialJobPartOf(ctx, id)
				if err != nil {
					return nil, nil, err
				}
				if partOf == jobID {
					queued = append(queued, id)
				}
			}
		}
	}

	takenIds, err := b.client.LRange(ctx, b.keyTaken, 0, -1).Result()
	if err != nil {
		return nil, nil, err
	}
	for _, id := range takenIds {
		partOf, err := b.partialJobPartOf(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		if partOf == jobID {
			taken = append(taken, id)
		}
	}

	return queued, taken, nil
}

// partialJobPartOf returns the Job a PartialJob belongs to, or "" if the
// record is gone (a queue entry can outlive it).
func (b *RedisBackend) partialJobPartOf(ctx context.Context, partialJobID string) (string, error) {
	partialJob, err := b.getPartialJob(ctx, partialJobID)
	if err != nil || partialJob == nil {
		return "", err
	}
	return partialJob.PartOf, nil
}

// dropQueuedPartialJob removes a never-taken PartialJob, advancing the same
// sequence bookkeeping a completion would so a Parallel=false Job cannot
// stall on a slot that will now never run.
func (b *RedisBackend) dropQueuedPartialJob(ctx context.Context, jobID, partialJobID string) error {
	partialJob, err := b.getPartialJob(ctx, partialJobID)
	if err != nil || partialJob == nil {
		return err
	}

	queue := b.queueKey(partialJob.Kind, partialJob.Priority)
	if err := b.client.LRem(ctx, queue, 1, partialJobID).Err(); err != nil {
		return err
	}
	if err := b.jsonDel(ctx, b.keyPartial+partialJobID); err != nil {
		return err
	}

	// advanceSequence is a no-op for a Job without a Sequence, so it needs
	// no guard here.
	return b.advanceSequence(ctx, jobID)
}

// finalizeIfDismissed is finalizeIfDone for a cancelled Job, gated on
// "nothing of this Job is left to run" instead of on progress, which a
// dismissed Job never completes.
func (b *RedisBackend) finalizeIfDismissed(ctx context.Context, job *model.Job) error {
	fresh, err := b.getJob(ctx, job.Id)
	if err != nil || fresh == nil {
		return err
	}
	if fresh.Status != model.StatusDISMISSED || fresh.FinishedAt > 0 {
		return nil
	}

	queued, taken, err := b.livePartials(ctx, job.Id)
	if err != nil {
		return err
	}
	if len(queued) > 0 || len(taken) > 0 {
		return nil
	}

	// The same claim finalizeIfDone takes, so a dismissed wind-down and a
	// normal finalization can never both fire for one Job.
	claimed, err := b.client.SetNX(ctx, b.keyFinalized+job.Id, "1", 24*time.Hour).Result()
	if err != nil || !claimed {
		return err
	}

	// Progress is deliberately left where cancellation caught it: a Job
	// stopped at 3 of 10 reports 30%, not a completion it never reached.
	if err := b.jsonSet(ctx, b.keyJob+job.Id, "$.finishedAt", nowMillis()); err != nil {
		return err
	}
	logJobFinished(b.Logger, fresh, "dismissed job finished")

	// Cleanup still runs - it is the release-resources step - but followUps
	// never do.
	if fresh.Cleanup != nil {
		return b.PushPartialJob(fresh.Cleanup, false)
	}
	return b.onSettled(ctx, job.Id, true)
}

// DoneJob removes the Job. The finalize-claim key goes with the Job document:
// it would otherwise sit there until its own 24h TTL expires (s.
// finalizeIfDone), long after the Job it guards is gone.
func (b *RedisBackend) DoneJob(jobID string) error {
	ctx := context.Background()
	b.unwatchJob(jobID)

	_, err := b.client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.JSONDel(ctx, b.keyJob+jobID, "$")
		pipe.SRem(ctx, b.keyJobIDs, jobID)
		pipe.Del(ctx, b.keyFinalized+jobID)
		return nil
	})
	return err
}

func (b *RedisBackend) GetJobs() ([]*model.Job, error) {
	ctx := context.Background()

	ids, err := b.client.SMembers(ctx, b.keyJobIDs).Result()
	if err != nil {
		return nil, err
	}

	result := make([]*model.Job, 0, len(ids))
	for _, id := range ids {
		job, err := b.getJob(ctx, id)
		if err != nil {
			return nil, err
		}
		if job != nil {
			result = append(result, job)
		}
	}
	return result, nil
}

func (b *RedisBackend) GetJob(id string) (*model.Job, error) {
	return b.getJob(context.Background(), id)
}

func (b *RedisBackend) GetPartialJob(id string) (*model.PartialJob, error) {
	return b.getPartialJob(context.Background(), id)
}

func (b *RedisBackend) GetOpen(partialJobType string) ([]*model.PartialJob, error) {
	ctx := context.Background()

	priorities, err := b.priorities(ctx, partialJobType)
	if err != nil {
		return nil, err
	}

	partialJobs := make([]*model.PartialJob, 0)
	for _, p := range priorities {
		ids, err := b.client.LRange(ctx, b.queueKey(partialJobType, p), 0, -1).Result()
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			partialJob, err := b.getPartialJob(ctx, id)
			if err != nil {
				return nil, err
			}
			if partialJob != nil {
				partialJobs = append(partialJobs, partialJob)
			}
		}
	}
	return partialJobs, nil
}

func (b *RedisBackend) getPartialJobsByIDList(ctx context.Context, listKey string) ([]*model.PartialJob, error) {
	ids, err := b.client.LRange(ctx, listKey, 0, -1).Result()
	if err != nil {
		return nil, err
	}

	partialJobs := make([]*model.PartialJob, 0, len(ids))
	for _, id := range ids {
		partialJob, err := b.getPartialJob(ctx, id)
		if err != nil {
			return nil, err
		}
		if partialJob != nil {
			partialJobs = append(partialJobs, partialJob)
		}
	}
	return partialJobs, nil
}

func (b *RedisBackend) GetTaken() ([]*model.PartialJob, error) {
	return b.getPartialJobsByIDList(context.Background(), b.keyTaken)
}

func (b *RedisBackend) GetFailed() ([]*model.PartialJob, error) {
	return b.getPartialJobsByIDList(context.Background(), b.keyFailed)
}

func (b *RedisBackend) InitJob(jobID string, totalDelta int, updates []model.ProgressUpdate) error {
	ctx := context.Background()
	key := b.keyJob + jobID

	if err := b.jsonNumIncrBy(ctx, key, "$.progress.total", totalDelta); err != nil {
		return err
	}
	if err := b.jsonSet(ctx, key, "$.updatedAt", nowMillis()); err != nil {
		return err
	}
	if err := b.refreshJobPercent(ctx, jobID); err != nil {
		return err
	}
	return b.applyProgressUpdates(ctx, key, totalDelta, updates)
}

func (b *RedisBackend) UpdateJob(jobID string, currentDelta int, updates []model.ProgressUpdate) error {
	ctx := context.Background()
	defer b.publishJobChanged(ctx, jobID)
	key := b.keyJob + jobID

	if err := b.jsonNumIncrBy(ctx, key, "$.progress.current", currentDelta); err != nil {
		return err
	}
	if err := b.jsonSet(ctx, key, "$.updatedAt", nowMillis()); err != nil {
		return err
	}
	if err := b.refreshJobPercent(ctx, jobID); err != nil {
		return err
	}
	return b.applyProgressUpdates(ctx, key, currentDelta, updates)
}

// applyProgressUpdates is the generic, job-type-agnostic mechanism: it
// applies the same delta reported for PartialJob.current to each declared
// progressDetails path via an atomic JSON.NUMINCRBY, without the queue core
// needing to know the job type. The paths must already exist (initialized
// by the type-specific setup step, e.g. tileseedingdemo.SetupProcessor.setup
// via SetProgressDetails).
func (b *RedisBackend) applyProgressUpdates(ctx context.Context, key string, delta int, updates []model.ProgressUpdate) error {
	for _, u := range updates {
		d := delta
		if u.Operation == model.ProgressOperationSUBTRACT {
			d = -d
		}
		if err := b.jsonNumIncrBy(ctx, key, "$.progress.details."+u.Path, d); err != nil {
			return err
		}
	}
	return nil
}

// UpdatePartialJob reports progress for a single PartialJob: it applies
// currentDelta to PartialJob.current and to its Job's current, plus - if the
// PartialJob carries a progress-update descriptor (attached at creation time
// in setup) - to each progressDetails path that descriptor declares. This is
// the single generic entry point a JobProcessor calls with just
// (partialJobID, delta): a worker never reports the Job level separately,
// and the core never needs to know the job type, only what the PartialJob's
// own ProgressUpdates declare.
func (b *RedisBackend) UpdatePartialJob(partialJobID string, currentDelta int) error {
	ctx := context.Background()
	key := b.keyPartial + partialJobID

	partialJob, err := b.getPartialJob(ctx, partialJobID)
	if err != nil {
		return err
	}
	if partialJob == nil {
		return fmt.Errorf("partial job not found: %s", partialJobID)
	}
	if taken, err := b.isTaken(ctx, partialJobID); err != nil || !taken {
		if err == nil {
			logStaleUpdate(b.Logger, partialJobID)
		}
		return err
	}

	// Unlike a Job, a taken PartialJob has exactly one writer (the executor
	// that took it), so its percent can be derived from the copy read above
	// plus this delta - no re-read needed to learn the resulting current.
	partialJob.Update(currentDelta)

	if err := b.jsonNumIncrBy(ctx, key, "$.progress.current", currentDelta); err != nil {
		return err
	}
	if err := b.jsonSet(ctx, key, "$.updatedAt", partialJob.UpdatedAt); err != nil {
		return err
	}
	if err := b.setPercent(ctx, key, partialJob.Progress.Percent); err != nil {
		return err
	}

	if partialJob.PartOf != "" {
		return b.UpdateJob(partialJob.PartOf, currentDelta, partialJob.ProgressUpdates)
	}
	return nil
}

func (b *RedisBackend) registerSequence(ctx context.Context, partialJob *model.PartialJob) error {
	jobID := partialJob.PartOf
	job, err := b.getJob(ctx, jobID)
	if err != nil || job == nil {
		return err
	}
	if job.Sequence == nil || isSetupOrCleanup(job, partialJob.Id) {
		return nil
	}

	next := job.Sequence.Remaining
	job.Sequence.Remaining++
	err = b.jsonSet(ctx, b.keyJob+jobID, "$.sequence.remaining", job.Sequence.Remaining)
	if err != nil {
		return err
	}

	// Only assigned in memory: this runs before the PartialJob document
	// exists (PushPartialJob calls this ahead of putPartialJob), so writing
	// $.sequence here would fail with "new objects must be created at the
	// root". The putPartialJob that follows persists the whole document,
	// this field included.
	partialJob.Sequence = &next
	b.Logger.Trace().Str("job", jobID).Str("partialJob", partialJob.Id).Int("sequence", next).Msg("sequence slot registered")

	return nil
}

// advanceSequence decrements Job.sequenceRemaining[sequence] (the
// PartialJob that just finished or permanently failed) and, once a
// Sequence's count reaches zero, advances Job.currentSequence to the next
// one already known (registered by an earlier PushPartialJob covering all
// Sequences up front) - repeating in case that next Sequence turns out to
// already be empty too. A no-op for a Parallel=true Job (checked by the
// caller before this is ever invoked).
//
// The decrement itself is atomic (s. registerSequence), but the
// read-decide-advance step that follows re-reads the whole Job and is not
// itself atomic against another PartialJob of the very same Sequence
// finishing at the exact same instant - a narrow race specific to
// Parallel=false with more than one PartialJob per Sequence, accepted for
// now (every future completion re-triggers this check, so a missed
// advance is self-correcting as long as something eventually finishes at
// the Sequence current-sequence is stuck on).
func (b *RedisBackend) advanceSequence(ctx context.Context, jobID string) error {
	job, err := b.getJob(ctx, jobID)
	if err != nil || job == nil {
		return err
	}
	if job.Sequence == nil {
		return nil
	}

	job.Sequence.Remaining--
	err = b.jsonSet(ctx, b.keyJob+jobID, "$.sequence.remaining", job.Sequence.Remaining)
	if err != nil {
		return err
	}

	if job.Sequence.Remaining <= 0 {
		job.Sequence.Current = -1
	} else {
		job.Sequence.Current++
	}
	logSequenceAdvanced(b.Logger, job)

	if err := b.jsonSet(ctx, b.keyJob+jobID, "$.sequence.current", job.Sequence.Current); err != nil {
		return err
	}
	b.publish(ctx, b.channelWork, jobID)
	return nil
}

// Listen subscribes to this cluster's event channels. go-redis resubscribes
// on its own after a dropped connection, but whatever is published while it
// is down is lost, which the Runner's poll fallback covers.
func (b *RedisBackend) Listen(ctx context.Context, n Notifications) error {
	pubsub := b.client.SSubscribe(ctx, b.channelWork, b.channelCancel)
	_, err := pubsub.Receive(ctx)
	messages := pubsub.Channel()

	go func() {
		defer pubsub.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case msg, ok := <-messages:
				if !ok {
					return
				}
				switch msg.Channel {
				case b.channelWork:
					if n.OnWork != nil {
						n.OnWork()
					}
				case b.channelCancel:
					if n.OnCancel != nil {
						n.OnCancel(msg.Payload)
					}
				}
			}
		}
	}()

	if err != nil {
		return fmt.Errorf("subscribing to job events: %w", err)
	}
	return nil
}

// publish notifies listeners on a best-effort basis: the state change it
// announces is already stored, so a failure here must not fail the caller.
// Listeners that miss it catch up on their next poll.
func (b *RedisBackend) publish(ctx context.Context, channel, payload string) {
	if err := b.client.SPublish(ctx, channel, payload).Err(); err != nil {
		b.Logger.Warn().Err(err).Str("channel", channel).Msg("publishing job event failed")
	}
}

// publishJobChanged tells the process holding jobID's listener, if any, to
// re-read the Job (s. redisJobListeners). Publishing costs one command and
// nobody may be listening, which is cheaper than tracking who is.
func (b *RedisBackend) publishJobChanged(ctx context.Context, jobID string) {
	if jobID != "" {
		b.publish(ctx, b.channelJob, jobID)
	}
}

func (b *RedisBackend) isTaken(ctx context.Context, partialJobID string) (bool, error) {
	_, err := b.client.LPos(ctx, b.keyTaken, partialJobID, redis.LPosArgs{}).Result()
	if err == redis.Nil {
		return false, nil
	}
	return err == nil, err
}

// Heartbeat uses JSON.SET XX, so a PartialJob that finished and was deleted
// meanwhile is skipped instead of being recreated as a stub.
func (b *RedisBackend) Heartbeat(partialJobIDs []string) error {
	ctx := context.Background()
	now := nowMillis()
	for _, id := range partialJobIDs {
		if err := b.client.JSONSetMode(ctx, b.keyPartial+id, "$.updatedAt", now, "XX").Err(); err != nil && err != redis.Nil {
			return err
		}
	}
	return nil
}

// finish writes a Job's terminal fields in one MULTI/EXEC, so no reader, a
// progress listener in particular, sees finishedAt next to a status that is
// not final yet.
func (b *RedisBackend) finish(ctx context.Context, jobID string, fields map[string]any) error {
	key := b.keyJob + jobID
	_, err := b.client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		for path, value := range fields {
			pipe.JSONSet(ctx, key, path, value)
		}
		return nil
	})
	return err
}

// Close ends the progress-listener subscription and closes the client. The
// backend cannot be used afterwards.
func (b *RedisBackend) Close() error {
	w := &b.jobListeners
	w.mu.Lock()
	if w.stop != nil {
		w.stop()
		w.stop = nil
	}
	clear(w.listeners)
	clear(w.pending)
	w.mu.Unlock()

	return b.client.Close()
}
