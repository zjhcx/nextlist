package handles

import (
	"context"
	"fmt"

	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
)

func ListDriverInfo(ctx context.Context, c *app.RequestContext) {
	common.SuccessResp(c, op.GetDriverInfoMap())
}

func ListDriverNames(ctx context.Context, c *app.RequestContext) {
	common.SuccessResp(c, op.GetDriverNames())
}

func GetDriverInfo(ctx context.Context, c *app.RequestContext) {
	driverName := c.Query("driver")
	infoMap := op.GetDriverInfoMap()
	items, ok := infoMap[driverName]
	if !ok {
		common.ErrorStrResp(c, fmt.Sprintf("driver [%s] not found", driverName), 404)
		return
	}
	common.SuccessResp(c, items)
}
