package db

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/cache"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

const (
	sessionCacheTTL      = 30 * time.Second
	sessionTouchInterval = time.Minute
	defaultMaxSessions   = 10000
	maxFastShardSessions = 64
)

type cachedUserSession struct {
	session         model.UserSession
	cachedUntilNano int64
	expiresAtNano   int64
	epoch           uint64
	lastTouchNano   *atomic.Int64
}

type sessionShard struct {
	mu       sync.RWMutex
	sessions map[string]cachedUserSession
	peak     int
	fastSnap atomic.Pointer[map[string]cachedUserSession]
}

type shardedSessionStore struct {
	shards       []sessionShard
	shardMask    uint64
	maxEntries   atomic.Int64
	totalEntries atomic.Int64
	evictCursor  atomic.Uint64

	epochMu   sync.Mutex
	epochSnap atomic.Pointer[map[uint]uint64]
}

var (
	sessionStoreOnce sync.Once
	sessionStoreInst *shardedSessionStore
)

func getSessionStore() *shardedSessionStore {
	sessionStoreOnce.Do(func() {
		n := cache.DefaultCacheShards()
		p := conf.ActiveRuntimeProfile()
		maxCap := p.SessionCacheEntries
		if maxCap <= 0 {
			maxCap = defaultMaxSessions
		}
		st := &shardedSessionStore{
			shards:    make([]sessionShard, n),
			shardMask: uint64(n - 1),
		}
		st.maxEntries.Store(int64(maxCap))
		cache.RegisterManagedGC(st.gcSweep, st.liveCount)
		cache.RegisterRebalance(func(rp conf.RuntimeProfile) {
			if rp.SessionCacheEntries > 0 {
				st.maxEntries.Store(int64(rp.SessionCacheEntries))
				if st.totalEntries.Load() > int64(rp.SessionCacheEntries) {
					st.enforceLimit(int64(rp.SessionCacheEntries), time.Now().UnixNano())
				}
			}
		})
		sessionStoreInst = st
	})
	return sessionStoreInst
}

func (st *shardedSessionStore) shardFor(id string) *sessionShard {
	return &st.shards[cache.HashKey(id)&st.shardMask]
}

func (st *shardedSessionStore) liveCount() int {
	n := int(st.totalEntries.Load())
	if n < 0 {
		return 0
	}
	return n
}

func (st *shardedSessionStore) userEpoch(userID uint) uint64 {
	m := st.epochSnap.Load()
	if m == nil {
		return 0
	}
	return (*m)[userID]
}

func (st *shardedSessionStore) bumpUserEpoch(userID uint) uint64 {
	st.epochMu.Lock()
	defer st.epochMu.Unlock()
	prev := st.epochSnap.Load()
	var next map[uint]uint64
	if prev != nil {
		next = make(map[uint]uint64, len(*prev)+1)
		for k, v := range *prev {
			next[k] = v
		}
	} else {
		next = make(map[uint]uint64, 1)
	}
	next[userID]++
	val := next[userID]
	st.epochSnap.Store(&next)
	return val
}

func (s *sessionShard) publishFastSnapLocked() {
	n := len(s.sessions)
	if n == 0 || n > maxFastShardSessions {
		s.fastSnap.Store(nil)
		return
	}
	snap := make(map[string]cachedUserSession, n)
	for k, v := range s.sessions {
		snap[k] = v
	}
	s.fastSnap.Store(&snap)
}

func (st *shardedSessionStore) enforceLimit(limit int64, nowNano int64) {
	if limit <= 0 || st.totalEntries.Load() <= limit {
		return
	}
	nShards := uint64(len(st.shards))
	start := st.evictCursor.Add(1)
	for i := range nShards {
		if st.totalEntries.Load() <= limit {
			return
		}
		s := &st.shards[(start+i)&st.shardMask]
		s.mu.Lock()
		removed := 0
		for k, v := range s.sessions {
			if nowNano >= v.cachedUntilNano || nowNano >= v.expiresAtNano {
				delete(s.sessions, k)
				removed++
			}
		}
		if removed > 0 {
			s.sessions, s.peak = cache.CompactStringMap(s.sessions, s.peak)
			s.publishFastSnapLocked()
			st.totalEntries.Add(-int64(removed))
		}
		s.mu.Unlock()
	}

	for st.totalEntries.Load() > limit {
		evictedAny := false
		for i := range nShards {
			if st.totalEntries.Load() <= limit {
				return
			}
			s := &st.shards[(start+i)&st.shardMask]
			s.mu.Lock()
			for k := range s.sessions {
				delete(s.sessions, k)
				st.totalEntries.Add(-1)
				evictedAny = true
				break
			}
			if len(s.sessions) == 0 {
				s.sessions = nil
				s.peak = 0
			}
			s.publishFastSnapLocked()
			s.mu.Unlock()
		}
		if !evictedAny {
			break
		}
	}
}

func (st *shardedSessionStore) gcSweep() (live, evicted int) {
	if st.totalEntries.Load() <= 0 {
		return 0, 0
	}
	nowNano := time.Now().UnixNano()
	for i := range st.shards {
		s := &st.shards[i]
		s.mu.Lock()
		if len(s.sessions) == 0 {
			s.sessions = nil
			s.peak = 0
			s.fastSnap.Store(nil)
			s.mu.Unlock()
			continue
		}
		removed := 0
		for k, v := range s.sessions {
			if nowNano >= v.cachedUntilNano || nowNano >= v.expiresAtNano || v.epoch != st.userEpoch(v.session.UserID) {
				delete(s.sessions, k)
				removed++
			}
		}
		s.sessions, s.peak = cache.CompactStringMap(s.sessions, s.peak)
		if removed > 0 {
			s.publishFastSnapLocked()
			st.totalEntries.Add(-int64(removed))
			evicted += removed
		}
		shardLive := len(s.sessions)
		s.mu.Unlock()
		live += shardLive
	}
	return live, evicted
}

func resetUserSessionCache() {
	if sessionStoreInst == nil {
		return
	}
	st := sessionStoreInst
	var cleared int64
	for i := range st.shards {
		s := &st.shards[i]
		s.mu.Lock()
		cleared += int64(len(s.sessions))
		s.sessions = nil
		s.peak = 0
		s.fastSnap.Store(nil)
		s.mu.Unlock()
	}
	if cleared > 0 {
		st.totalEntries.Add(-cleared)
	}
	st.epochMu.Lock()
	st.epochSnap.Store(nil)
	st.epochMu.Unlock()
}

func cacheUserSession(session *model.UserSession, now time.Time) {
	if session == nil || !session.ExpiresAt.After(now) {
		return
	}
	st := getSessionStore()
	nowNano := now.UnixNano()
	until := now.Add(sessionCacheTTL)
	if session.ExpiresAt.Before(until) {
		until = session.ExpiresAt
	}
	epoch := st.userEpoch(session.UserID)

	s := st.shardFor(session.ID)
	s.mu.Lock()
	if s.sessions == nil {
		s.sessions = make(map[string]cachedUserSession)
	}
	prev, existed := s.sessions[session.ID]
	var touchPtr *atomic.Int64
	if existed && prev.lastTouchNano != nil {
		touchPtr = prev.lastTouchNano
	} else {
		touchPtr = &atomic.Int64{}
	}
	if !session.LastActiveAt.IsZero() && now.Sub(session.LastActiveAt) < sessionTouchInterval {
		if prevTouch := touchPtr.Load(); session.LastActiveAt.UnixNano() > prevTouch {
			touchPtr.Store(session.LastActiveAt.UnixNano())
		}
	}
	s.sessions[session.ID] = cachedUserSession{
		session:         *session,
		cachedUntilNano: until.UnixNano(),
		expiresAtNano:   session.ExpiresAt.UnixNano(),
		epoch:           epoch,
		lastTouchNano:   touchPtr,
	}
	if len(s.sessions) > s.peak {
		s.peak = len(s.sessions)
	}
	if !existed {
		st.totalEntries.Add(1)
	}
	s.publishFastSnapLocked()
	s.mu.Unlock()

	if limit := st.maxEntries.Load(); limit > 0 && st.totalEntries.Load() > limit {
		st.enforceLimit(limit, nowNano)
	}
	cache.NotifyActivity()
}

func CreateUserSession(session *model.UserSession) error {
	if err := db.Create(session).Error; err != nil {
		return err
	}
	cacheUserSession(session, time.Now())
	return nil
}

func lookupCachedSession(st *shardedSessionStore, id string, nowNano int64) (cachedUserSession, bool) {
	if st.totalEntries.Load() <= 0 {
		return cachedUserSession{}, false
	}
	s := st.shardFor(id)
	if snap := s.fastSnap.Load(); snap != nil {
		if entry, ok := (*snap)[id]; ok {
			if nowNano < entry.cachedUntilNano && nowNano < entry.expiresAtNano && entry.epoch == st.userEpoch(entry.session.UserID) {
				return entry, true
			}
		}
		return cachedUserSession{}, false
	}
	s.mu.RLock()
	entry, ok := s.sessions[id]
	s.mu.RUnlock()
	if ok && nowNano < entry.cachedUntilNano && nowNano < entry.expiresAtNano && entry.epoch == st.userEpoch(entry.session.UserID) {
		return entry, true
	}
	return cachedUserSession{}, false
}

func GetUserSession(id string) (*model.UserSession, error) {
	now := time.Now()
	nowNano := now.UnixNano()
	if sessionStoreInst != nil {
		if entry, ok := lookupCachedSession(sessionStoreInst, id, nowNano); ok {
			cp := entry.session
			if lastTouch := entry.lastTouchNano.Load(); lastTouch > 0 && lastTouch > cp.LastActiveAt.UnixNano() {
				cp.LastActiveAt = time.Unix(0, lastTouch)
			}
			return &cp, nil
		}
	}

	var session model.UserSession
	err := db.Where("id = ? AND expires_at > ?", id, now).Take(&session).Error
	if err != nil {
		return &session, err
	}
	cacheUserSession(&session, now)
	return &session, nil
}

// ValidateAndTouchUserSession validates an active session's PwdTS and performs
// throttled last_active_at updates without copying UserSession structs or
// acquiring mutexes on the hot path.
func ValidateAndTouchUserSession(id string, expectedPwdTS int64) bool {
	now := time.Now()
	nowNano := now.UnixNano()
	if sessionStoreInst != nil {
		if entry, ok := lookupCachedSession(sessionStoreInst, id, nowNano); ok {
			if entry.session.PwdTS != expectedPwdTS {
				return false
			}
			lastTouch := entry.lastTouchNano.Load()
			if lastTouch > 0 && nowNano-lastTouch < int64(sessionTouchInterval) {
				return true
			}
			touchCachedEntry(entry, id, now, nowNano)
			return true
		}
	}

	session, err := GetUserSession(id)
	if err != nil || session.PwdTS != expectedPwdTS {
		return false
	}
	TouchUserSession(id)
	return true
}

func touchCachedEntry(entry cachedUserSession, id string, now time.Time, nowNano int64) {
	for {
		prev := entry.lastTouchNano.Load()
		if prev > 0 && nowNano-prev < int64(sessionTouchInterval) {
			return
		}
		if entry.lastTouchNano.CompareAndSwap(prev, nowNano) {
			db.Model(&model.UserSession{}).
				Where("id = ? AND last_active_at < ?", id, now.Add(-sessionTouchInterval)).
				Update("last_active_at", now)
			return
		}
	}
}

func TouchUserSession(id string) {
	now := time.Now()
	nowNano := now.UnixNano()
	st := getSessionStore()
	if entry, ok := lookupCachedSession(st, id, nowNano); ok {
		touchCachedEntry(entry, id, now, nowNano)
		return
	}

	s := st.shardFor(id)
	s.mu.Lock()
	if entry, ok := s.sessions[id]; ok {
		s.mu.Unlock()
		touchCachedEntry(entry, id, now, nowNano)
		return
	}
	s.mu.Unlock()

	db.Model(&model.UserSession{}).
		Where("id = ? AND last_active_at < ?", id, now.Add(-sessionTouchInterval)).
		Update("last_active_at", now)
}

func ListUserSessions(user *model.User) ([]model.UserSession, error) {
	sessions := make([]model.UserSession, 0)
	err := db.Where("user_id = ? AND pwd_ts = ? AND expires_at > ?", user.ID, user.PwdTS, time.Now()).Order("last_active_at DESC").Find(&sessions).Error
	return sessions, err
}

func DeleteUserSession(userID uint, id string) error {
	if err := db.Where("user_id = ? AND id = ?", userID, id).Delete(&model.UserSession{}).Error; err != nil {
		return err
	}
	if sessionStoreInst == nil {
		return nil
	}
	st := sessionStoreInst
	s := st.shardFor(id)
	s.mu.Lock()
	if entry, ok := s.sessions[id]; ok && entry.session.UserID == userID {
		delete(s.sessions, id)
		if len(s.sessions) == 0 {
			s.sessions = nil
			s.peak = 0
		}
		s.publishFastSnapLocked()
		st.totalEntries.Add(-1)
	}
	s.mu.Unlock()
	return nil
}

func DeleteOtherUserSessions(userID uint, currentID string) error {
	if err := db.Where("user_id = ? AND id <> ?", userID, currentID).Delete(&model.UserSession{}).Error; err != nil {
		return err
	}
	if sessionStoreInst == nil {
		return nil
	}
	st := sessionStoreInst
	newEpoch := st.bumpUserEpoch(userID)
	for i := range st.shards {
		s := &st.shards[i]
		s.mu.Lock()
		changed := false
		removed := 0
		for id, entry := range s.sessions {
			if entry.session.UserID != userID {
				continue
			}
			if id == currentID {
				entry.epoch = newEpoch
				s.sessions[id] = entry
				changed = true
			} else {
				delete(s.sessions, id)
				removed++
				changed = true
			}
		}
		if removed > 0 {
			s.sessions, s.peak = cache.CompactStringMap(s.sessions, s.peak)
			st.totalEntries.Add(-int64(removed))
		}
		if changed {
			s.publishFastSnapLocked()
		}
		s.mu.Unlock()
	}
	return nil
}
