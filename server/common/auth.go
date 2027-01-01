package common

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/cache"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/cloudwego/hertz/pkg/app"
	"github.com/golang-jwt/jwt/v4"
	"github.com/google/uuid"
)

var SecretKey []byte

type UserClaims struct {
	Username string `json:"username"`
	PwdTS    int64  `json:"pwd_ts"`
	jwt.RegisteredClaims
}

const (
	verifiedTokenCacheTTL = 30 * time.Second
	maxFastTokenEntries   = 64
)

type cachedVerifiedToken struct {
	claims         *UserClaims
	validUntilNano int64
}

type verifiedTokenShard struct {
	mu       sync.RWMutex
	entries  map[[32]byte]cachedVerifiedToken
	peak     int
	fastSnap atomic.Pointer[map[[32]byte]cachedVerifiedToken]
}

type verifiedTokenStore struct {
	shards       []verifiedTokenShard
	shardMask    uint64
	maxEntries   atomic.Int64
	totalEntries atomic.Int64
	evictCursor  atomic.Uint64
}

var (
	tokenStoreOnce sync.Once
	tokenStoreInst *verifiedTokenStore
)

func getVerifiedTokenStore() *verifiedTokenStore {
	tokenStoreOnce.Do(func() {
		n := cache.DefaultCacheShards()
		p := conf.ActiveRuntimeProfile()
		maxCap := p.SessionCacheEntries
		if maxCap <= 0 {
			maxCap = 256
		}
		st := &verifiedTokenStore{
			shards:    make([]verifiedTokenShard, n),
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
		tokenStoreInst = st
	})
	return tokenStoreInst
}

func tokenCacheKey(secret []byte, tokenString string) [32]byte {
	total := 8 + len(secret) + len(tokenString)
	var stackBuf [512]byte
	if total <= len(stackBuf) {
		binary.LittleEndian.PutUint64(stackBuf[:8], uint64(len(secret)))
		n := 8 + copy(stackBuf[8:], secret)
		n += copy(stackBuf[n:], tokenString)
		return sha256.Sum256(stackBuf[:n])
	}
	buf := make([]byte, total)
	binary.LittleEndian.PutUint64(buf[:8], uint64(len(secret)))
	n := 8 + copy(buf[8:], secret)
	copy(buf[n:], tokenString)
	return sha256.Sum256(buf)
}

func (st *verifiedTokenStore) shardFor(key [32]byte) *verifiedTokenShard {
	h := binary.LittleEndian.Uint64(key[:8])
	return &st.shards[h&st.shardMask]
}

func (st *verifiedTokenStore) liveCount() int {
	n := int(st.totalEntries.Load())
	if n < 0 {
		return 0
	}
	return n
}

func (s *verifiedTokenShard) publishFastSnapLocked() {
	n := len(s.entries)
	if n == 0 || n > maxFastTokenEntries {
		s.fastSnap.Store(nil)
		return
	}
	snap := make(map[[32]byte]cachedVerifiedToken, n)
	for k, v := range s.entries {
		snap[k] = v
	}
	s.fastSnap.Store(&snap)
}

func (s *verifiedTokenShard) compactLocked() {
	n := len(s.entries)
	if n == 0 {
		s.entries = nil
		s.peak = 0
		return
	}
	if s.peak >= 64 && n*4 <= s.peak {
		shrunk := make(map[[32]byte]cachedVerifiedToken, n)
		for k, v := range s.entries {
			shrunk[k] = v
		}
		s.entries = shrunk
		s.peak = n
		return
	}
	if n > s.peak {
		s.peak = n
	}
}

func (st *verifiedTokenStore) lookup(key [32]byte, nowNano int64) (*UserClaims, bool) {
	if st.totalEntries.Load() <= 0 {
		return nil, false
	}
	s := st.shardFor(key)
	if snap := s.fastSnap.Load(); snap != nil {
		if entry, ok := (*snap)[key]; ok && nowNano < entry.validUntilNano {
			return entry.claims, true
		}
		return nil, false
	}
	s.mu.RLock()
	entry, ok := s.entries[key]
	s.mu.RUnlock()
	if ok && nowNano < entry.validUntilNano {
		return entry.claims, true
	}
	return nil, false
}

func (st *verifiedTokenStore) store(key [32]byte, claims *UserClaims, now time.Time) {
	until := now.Add(verifiedTokenCacheTTL)
	if claims.ExpiresAt != nil && claims.ExpiresAt.Time.Before(until) {
		until = claims.ExpiresAt.Time
	}
	if !until.After(now) {
		return
	}
	nowNano := now.UnixNano()
	s := st.shardFor(key)
	s.mu.Lock()
	if s.entries == nil {
		s.entries = make(map[[32]byte]cachedVerifiedToken)
	}
	_, existed := s.entries[key]
	s.entries[key] = cachedVerifiedToken{
		claims:         claims,
		validUntilNano: until.UnixNano(),
	}
	if len(s.entries) > s.peak {
		s.peak = len(s.entries)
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

func (st *verifiedTokenStore) delete(key [32]byte) {
	if st.totalEntries.Load() <= 0 {
		return
	}
	s := st.shardFor(key)
	s.mu.Lock()
	if _, ok := s.entries[key]; ok {
		delete(s.entries, key)
		s.compactLocked()
		s.publishFastSnapLocked()
		st.totalEntries.Add(-1)
	}
	s.mu.Unlock()
}

func (st *verifiedTokenStore) enforceLimit(limit int64, nowNano int64) {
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
		for k, v := range s.entries {
			if nowNano >= v.validUntilNano {
				delete(s.entries, k)
				removed++
			}
		}
		if removed > 0 {
			s.compactLocked()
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
			for k := range s.entries {
				delete(s.entries, k)
				st.totalEntries.Add(-1)
				evictedAny = true
				break
			}
			s.compactLocked()
			s.publishFastSnapLocked()
			s.mu.Unlock()
		}
		if !evictedAny {
			break
		}
	}
}

func (st *verifiedTokenStore) gcSweep() (live, evicted int) {
	if st.totalEntries.Load() <= 0 {
		return 0, 0
	}
	nowNano := time.Now().UnixNano()
	for i := range st.shards {
		s := &st.shards[i]
		s.mu.Lock()
		if len(s.entries) == 0 {
			s.entries = nil
			s.peak = 0
			s.fastSnap.Store(nil)
			s.mu.Unlock()
			continue
		}
		removed := 0
		for k, v := range s.entries {
			if nowNano >= v.validUntilNano {
				delete(s.entries, k)
				removed++
			}
		}
		if removed > 0 {
			s.compactLocked()
			s.publishFastSnapLocked()
			st.totalEntries.Add(-int64(removed))
			evicted += removed
		}
		shardLive := len(s.entries)
		s.mu.Unlock()
		live += shardLive
	}
	return live, evicted
}

func GenerateToken(user *model.User, contexts ...*app.RequestContext) (tokenString string, err error) {
	now := time.Now()
	claim := UserClaims{
		Username: user.Username,
		PwdTS:    user.PwdTS,
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        uuid.NewString(),
			ExpiresAt: jwt.NewNumericDate(now.Add(time.Duration(conf.Conf.TokenExpiresIn) * time.Hour)),
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
		}}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claim)
	tokenString, err = token.SignedString(SecretKey)
	if err != nil {
		return "", err
	}
	session := model.UserSession{ID: claim.ID, UserID: user.ID, PwdTS: user.PwdTS,
		CreatedAt: now, LastActiveAt: now, ExpiresAt: claim.ExpiresAt.Time}
	if len(contexts) > 0 && contexts[0] != nil {
		session.IP = contexts[0].ClientIP()
		session.UserAgent = string(contexts[0].UserAgent())
	}
	if err = db.CreateUserSession(&session); err != nil {
		return "", err
	}
	getVerifiedTokenStore().store(tokenCacheKey(SecretKey, tokenString), &claim, now)
	return tokenString, err
}

func ParseToken(tokenString string) (*UserClaims, error) {
	if tokenString == "" {
		return nil, errors.New("that's not even a token")
	}
	now := time.Now()
	key := tokenCacheKey(SecretKey, tokenString)
	if tokenStoreInst != nil {
		if claims, ok := tokenStoreInst.lookup(key, now.UnixNano()); ok {
			if !db.ValidateAndTouchUserSession(claims.ID, claims.PwdTS) {
				tokenStoreInst.delete(key)
				return nil, errors.New("token is invalidated")
			}
			return claims, nil
		}
	}

	token, err := jwt.ParseWithClaims(tokenString, &UserClaims{}, func(token *jwt.Token) (interface{}, error) {
		return SecretKey, nil
	}, jwt.WithValidMethods([]string{"HS256"}))
	if err != nil {
		if ve, ok := err.(*jwt.ValidationError); ok {
			if ve.Errors&jwt.ValidationErrorMalformed != 0 {
				return nil, errors.New("that's not even a token")
			} else if ve.Errors&jwt.ValidationErrorExpired != 0 {
				return nil, errors.New("token is expired")
			} else if ve.Errors&jwt.ValidationErrorNotValidYet != 0 {
				return nil, errors.New("token not active yet")
			} else {
				return nil, errors.New("couldn't handle this token")
			}
		}
	}
	if token == nil {
		return nil, errors.New("invalid token")
	}
	if claims, ok := token.Claims.(*UserClaims); ok && token.Valid {
		if !db.ValidateAndTouchUserSession(claims.ID, claims.PwdTS) {
			return nil, errors.New("token is invalidated")
		}
		getVerifiedTokenStore().store(key, claims, now)
		return claims, nil
	}
	return nil, errors.New("couldn't handle this token")
}

func InvalidateToken(tokenString string) error {
	if tokenString == "" {
		return nil // don't invalidate empty guest token
	}
	claims, err := ParseToken(tokenString)
	if err != nil {
		return nil
	}
	if tokenStoreInst != nil {
		tokenStoreInst.delete(tokenCacheKey(SecretKey, tokenString))
	}
	session, err := db.GetUserSession(claims.ID)
	if err != nil {
		return err
	}
	return db.DeleteUserSession(session.UserID, claims.ID)
}

func IsTokenInvalidated(tokenString string) bool {
	_, err := ParseToken(tokenString)
	return err != nil
}
