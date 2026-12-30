package db

import (
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

const (
	sessionCacheTTL      = 30 * time.Second
	sessionTouchInterval = time.Minute
	maxCachedSessions    = 10000
)

type cachedUserSession struct {
	session     model.UserSession
	cachedUntil time.Time
	epoch       uint64
}

var (
	sessionCacheMu sync.RWMutex
	sessionCache   = make(map[string]cachedUserSession)
	sessionTouch   = make(map[string]time.Time)
	userEpoch      = make(map[uint]uint64)
)

func resetUserSessionCache() {
	sessionCacheMu.Lock()
	sessionCache = make(map[string]cachedUserSession)
	sessionTouch = make(map[string]time.Time)
	userEpoch = make(map[uint]uint64)
	sessionCacheMu.Unlock()
}

func cacheUserSessionLocked(session *model.UserSession, now time.Time) {
	if session == nil || !session.ExpiresAt.After(now) {
		return
	}
	if len(sessionCache) >= maxCachedSessions {
		for k, v := range sessionCache {
			if !now.Before(v.cachedUntil) || !v.session.ExpiresAt.After(now) {
				delete(sessionCache, k)
				delete(sessionTouch, k)
			}
		}
		if len(sessionCache) >= maxCachedSessions {
			clear(sessionCache)
			clear(sessionTouch)
		}
	}
	until := now.Add(sessionCacheTTL)
	if session.ExpiresAt.Before(until) {
		until = session.ExpiresAt
	}
	sessionCache[session.ID] = cachedUserSession{
		session:     *session,
		cachedUntil: until,
		epoch:       userEpoch[session.UserID],
	}
	if !session.LastActiveAt.IsZero() && now.Sub(session.LastActiveAt) < sessionTouchInterval {
		sessionTouch[session.ID] = session.LastActiveAt
	}
}

func CreateUserSession(session *model.UserSession) error {
	if err := db.Create(session).Error; err != nil {
		return err
	}
	now := time.Now()
	sessionCacheMu.Lock()
	cacheUserSessionLocked(session, now)
	sessionCacheMu.Unlock()
	return nil
}

func GetUserSession(id string) (*model.UserSession, error) {
	now := time.Now()
	sessionCacheMu.RLock()
	if entry, ok := sessionCache[id]; ok {
		if now.Before(entry.cachedUntil) && entry.session.ExpiresAt.After(now) && entry.epoch == userEpoch[entry.session.UserID] {
			s := entry.session
			sessionCacheMu.RUnlock()
			return &s, nil
		}
	}
	sessionCacheMu.RUnlock()

	var session model.UserSession
	err := db.Where("id = ? AND expires_at > ?", id, now).Take(&session).Error
	if err != nil {
		return &session, err
	}
	sessionCacheMu.Lock()
	cacheUserSessionLocked(&session, now)
	sessionCacheMu.Unlock()
	return &session, nil
}

func TouchUserSession(id string) {
	now := time.Now()
	sessionCacheMu.RLock()
	if last, ok := sessionTouch[id]; ok && now.Sub(last) < sessionTouchInterval {
		sessionCacheMu.RUnlock()
		return
	}
	sessionCacheMu.RUnlock()

	sessionCacheMu.Lock()
	if last, ok := sessionTouch[id]; ok && now.Sub(last) < sessionTouchInterval {
		sessionCacheMu.Unlock()
		return
	}
	sessionTouch[id] = now
	if entry, ok := sessionCache[id]; ok {
		entry.session.LastActiveAt = now
		sessionCache[id] = entry
	}
	sessionCacheMu.Unlock()

	db.Model(&model.UserSession{}).Where("id = ? AND last_active_at < ?", id, now.Add(-sessionTouchInterval)).Update("last_active_at", now)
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
	sessionCacheMu.Lock()
	if entry, ok := sessionCache[id]; ok && entry.session.UserID == userID {
		delete(sessionCache, id)
		delete(sessionTouch, id)
	}
	sessionCacheMu.Unlock()
	return nil
}

func DeleteOtherUserSessions(userID uint, currentID string) error {
	if err := db.Where("user_id = ? AND id <> ?", userID, currentID).Delete(&model.UserSession{}).Error; err != nil {
		return err
	}
	sessionCacheMu.Lock()
	userEpoch[userID]++
	for id, entry := range sessionCache {
		if entry.session.UserID == userID && id != currentID {
			delete(sessionCache, id)
			delete(sessionTouch, id)
		}
	}
	if entry, ok := sessionCache[currentID]; ok && entry.session.UserID == userID {
		entry.epoch = userEpoch[userID]
		sessionCache[currentID] = entry
	}
	sessionCacheMu.Unlock()
	return nil
}
