package model

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
	"unsafe"

	"github.com/OpenListTeam/OpenList/v4/internal/cache"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils/random"
	"github.com/go-webauthn/webauthn/webauthn"
)

const (
	GENERAL = iota
	GUEST   // only one exists
	ADMIN
)

const (
	StaticHashSalt = "https://github.com/alist-org/alist"

	InvalidUsernameOrPassword      = "Invalid username or password"
	Invalid2FACode                 = "Invalid 2FA code"
	TooManyAttempts                = "Too many unsuccessful sign-in attempts have been made using an incorrect username or password, Try again later."
	DatabaseTemporarilyUnavailable = "database temporarily unavailable"
	GuestCannotUpdateProfile       = "Guest user can not update profile"
	GuestCannotGenerate2FA         = "Guest user can not generate 2FA code"
)

var LoginCache = func() *cache.MemCache[int] {
	c := cache.NewMemCache[int](cache.WithMaxEntries[int](max(256, conf.ActiveRuntimeProfile().SessionCacheEntries*2)))
	cache.RegisterRebalance(func(p conf.RuntimeProfile) {
		c.SetMaxEntries(max(256, p.SessionCacheEntries*2))
	})
	return c
}()

var (
	DefaultLockDuration   = time.Minute * 5
	DefaultMaxAuthRetries = 5
)

type User struct {
	ID       uint   `json:"id" gorm:"primaryKey"`                      // unique key
	Username string `json:"username" gorm:"unique" binding:"required"` // username
	PwdHash  string `json:"-"`                                         // password hash
	PwdTS    int64  `json:"-"`                                         // password timestamp
	Salt     string `json:"-"`                                         // unique salt
	Password string `json:"password"`                                  // password
	BasePath string `json:"base_path"`                                 // base path
	Role     int    `json:"role"`                                      // user's role
	Disabled bool   `json:"disabled"`
	// Determine permissions by bit
	//   0:  can see hidden files
	//   1:  can access without password
	//   2:  can add offline download tasks
	//   3:  can mkdir and upload
	//   4:  can rename
	//   5:  can move
	//   6:  can copy
	//   7:  can remove
	//   8:  webdav read
	//   9:  webdav write
	//   10: ftp/sftp login and read
	//   11: ftp/sftp write
	//   12: can read archives
	//   13: can decompress archives
	//   14: can share
	//   15: can customize share id
	Permission int32  `json:"permission"`
	OtpSecret  string `json:"-"`
	SsoID      string `json:"sso_id"` // unique by sso platform
	Authn      string `gorm:"type:text" json:"-"`
	AllowLdap  bool   `json:"allow_ldap" gorm:"default:true"`
}

func (u *User) IsGuest() bool {
	return u.Role == GUEST
}

func (u *User) IsAdmin() bool {
	return u.Role == ADMIN
}

func (u *User) ValidateRawPassword(password string) error {
	var staticHex [sha256.Size * 2]byte
	sha256DashHexInto(&staticHex, password, StaticHashSalt)
	var finalHex [sha256.Size * 2]byte
	sha256DashBytesStrHexInto(&finalHex, staticHex[:], u.Salt)
	if len(u.PwdHash) != len(finalHex) || subtle.ConstantTimeCompare(unsafe.Slice(unsafe.StringData(u.PwdHash), len(u.PwdHash)), finalHex[:]) != 1 {
		return errs.WrongPassword
	}
	return nil
}

func (u *User) ValidatePwdStaticHash(pwdStaticHash string) error {
	if pwdStaticHash == "" {
		return errs.EmptyPassword
	}
	var finalHex [sha256.Size * 2]byte
	sha256DashHexInto(&finalHex, pwdStaticHash, u.Salt)
	if len(u.PwdHash) != len(finalHex) || subtle.ConstantTimeCompare(unsafe.Slice(unsafe.StringData(u.PwdHash), len(u.PwdHash)), finalHex[:]) != 1 {
		return errs.WrongPassword
	}
	return nil
}

func (u *User) SetPassword(pwd string) *User {
	u.Salt = random.String(16)
	u.PwdHash = TwoHashPwd(pwd, u.Salt)
	u.PwdTS = time.Now().Unix()
	return u
}

func CanSeeHides(permission int32) bool {
	return permission&1 == 1
}

func (u *User) CanSeeHides() bool {
	return CanSeeHides(u.Permission)
}

func CanAccessWithoutPassword(permission int32) bool {
	return (permission>>1)&1 == 1
}

func (u *User) CanAccessWithoutPassword() bool {
	return CanAccessWithoutPassword(u.Permission)
}

func CanAddOfflineDownloadTasks(permission int32) bool {
	return (permission>>2)&1 == 1
}

func (u *User) CanAddOfflineDownloadTasks() bool {
	return CanAddOfflineDownloadTasks(u.Permission)
}

func CanWriteContent(permission int32) bool {
	return (permission>>3)&1 == 1
}

func (u *User) CanWriteContent() bool {
	return CanWriteContent(u.Permission)
}

func CanRename(permission int32) bool {
	return (permission>>4)&1 == 1
}

func (u *User) CanRename() bool {
	return CanRename(u.Permission)
}

func CanMove(permission int32) bool {
	return (permission>>5)&1 == 1
}

func (u *User) CanMove() bool {
	return CanMove(u.Permission)
}

func CanCopy(permission int32) bool {
	return (permission>>6)&1 == 1
}

func (u *User) CanCopy() bool {
	return CanCopy(u.Permission)
}

func CanRemove(permission int32) bool {
	return (permission>>7)&1 == 1
}

func (u *User) CanRemove() bool {
	return CanRemove(u.Permission)
}

func CanWebdavRead(permission int32) bool {
	return (permission>>8)&1 == 1
}

func (u *User) CanWebdavRead() bool {
	return CanWebdavRead(u.Permission)
}

func CanWebdavManage(permission int32) bool {
	return (permission>>9)&1 == 1
}

func (u *User) CanWebdavManage() bool {
	return CanWebdavManage(u.Permission)
}

func CanFTPAccess(permission int32) bool {
	return (permission>>10)&1 == 1
}

func (u *User) CanFTPAccess() bool {
	return CanFTPAccess(u.Permission)
}

func CanFTPManage(permission int32) bool {
	return (permission>>11)&1 == 1
}

func (u *User) CanFTPManage() bool {
	return CanFTPManage(u.Permission)
}

func CanReadArchives(permission int32) bool {
	return (permission>>12)&1 == 1
}

func (u *User) CanReadArchives() bool {
	return CanReadArchives(u.Permission)
}

func CanDecompress(permission int32) bool {
	return (permission>>13)&1 == 1
}

func (u *User) CanDecompress() bool {
	return CanDecompress(u.Permission)
}

func CanShare(permission int32) bool {
	return (permission>>14)&1 == 1
}

func (u *User) CanShare() bool {
	return CanShare(u.Permission)
}

func CanCustomizeShareID(permission int32) bool {
	return (permission>>15)&1 == 1
}

func (u *User) CanCustomizeShareID() bool {
	return CanCustomizeShareID(u.Permission)
}

func (u *User) JoinPath(reqPath string) (string, error) {
	return utils.JoinBasePath(u.BasePath, reqPath)
}

func sha256DashHexInto(dst *[sha256.Size * 2]byte, left, right string) {
	total := len(left) + 1 + len(right)
	if total <= 256 {
		var buf [256]byte
		n := copy(buf[:], left)
		buf[n] = '-'
		n++
		n += copy(buf[n:], right)
		sum := sha256.Sum256(buf[:n])
		hex.Encode(dst[:], sum[:])
		return
	}
	h := sha256.New()
	if len(left) > 0 {
		_, _ = h.Write(unsafe.Slice(unsafe.StringData(left), len(left)))
	}
	_, _ = h.Write([]byte{'-'})
	if len(right) > 0 {
		_, _ = h.Write(unsafe.Slice(unsafe.StringData(right), len(right)))
	}
	var sum [sha256.Size]byte
	hex.Encode(dst[:], h.Sum(sum[:0]))
}

func sha256DashBytesStrHexInto(dst *[sha256.Size * 2]byte, left []byte, right string) {
	total := len(left) + 1 + len(right)
	if total <= 256 {
		var buf [256]byte
		n := copy(buf[:], left)
		buf[n] = '-'
		n++
		n += copy(buf[n:], right)
		sum := sha256.Sum256(buf[:n])
		hex.Encode(dst[:], sum[:])
		return
	}
	h := sha256.New()
	_, _ = h.Write(left)
	_, _ = h.Write([]byte{'-'})
	if len(right) > 0 {
		_, _ = h.Write(unsafe.Slice(unsafe.StringData(right), len(right)))
	}
	var sum [sha256.Size]byte
	hex.Encode(dst[:], h.Sum(sum[:0]))
}

func StaticHash(password string) string {
	var out [sha256.Size * 2]byte
	sha256DashHexInto(&out, password, StaticHashSalt)
	return string(out[:])
}

func HashPwd(static string, salt string) string {
	var out [sha256.Size * 2]byte
	sha256DashHexInto(&out, static, salt)
	return string(out[:])
}

func TwoHashPwd(password string, salt string) string {
	var staticHex [sha256.Size * 2]byte
	sha256DashHexInto(&staticHex, password, StaticHashSalt)
	var finalHex [sha256.Size * 2]byte
	sha256DashBytesStrHexInto(&finalHex, staticHex[:], salt)
	return string(finalHex[:])
}

func (u *User) WebAuthnID() []byte {
	bs := make([]byte, 8)
	binary.LittleEndian.PutUint64(bs, uint64(u.ID))
	return bs
}

func (u *User) WebAuthnName() string {
	return u.Username
}

func (u *User) WebAuthnDisplayName() string {
	return u.Username
}

func (u *User) WebAuthnCredentials() []webauthn.Credential {
	var res []webauthn.Credential
	err := json.Unmarshal([]byte(u.Authn), &res)
	if err != nil {
		fmt.Println(err)
	}
	return res
}

func (u *User) WebAuthnIcon() string {
	return "https://res.oplist.org/logo/logo.svg"
}
