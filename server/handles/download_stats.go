package handles

import (
	"context"
	"errors"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
	hutils "github.com/cloudwego/hertz/pkg/common/utils"
)

func PublicDownloadStats(ctx context.Context, c *app.RequestContext) {
	if !setting.GetBool(conf.ShowDownloadStats) {
		common.ErrorResp(c, errors.New("download stats are disabled"), 403)
		return
	}
	stats, err := db.GetDownloadStats()
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	common.SuccessResp(c, hutils.H{
		"download_count": stats.DownloadCount,
		"download_bytes": stats.DownloadBytes,
	})
}
