package sign

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/pkg/sign"
)

var onceArchive sync.Once
var instanceArchivePtr atomic.Pointer[sign.HMACSign]

func getArchiveSigner() *sign.HMACSign {
	onceArchive.Do(InstanceArchive)
	return instanceArchivePtr.Load()
}

func SignArchive(data string) string {
	expire := setting.GetInt(conf.LinkExpiration, 0)
	if expire == 0 {
		return NotExpiredArchive(data)
	}
	return WithDurationArchive(data, time.Duration(expire)*time.Hour)
}

func WithDurationArchive(data string, d time.Duration) string {
	return getArchiveSigner().Sign(data, time.Now().Add(d).Unix())
}

func NotExpiredArchive(data string) string {
	return getArchiveSigner().Sign(data, 0)
}

func VerifyArchive(data string, s string) error {
	return getArchiveSigner().Verify(data, s)
}

func InstanceArchive() {
	s := sign.NewHMACSign([]byte(setting.GetStr(conf.Token) + "-archive")).(sign.HMACSign)
	instanceArchivePtr.Store(&s)
}
