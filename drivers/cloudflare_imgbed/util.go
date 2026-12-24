package cloudflare_imgbed

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/go-resty/resty/v2"
	log "github.com/sirupsen/logrus"
)

const (
	listApi                 = "/api/manage/list"
	deleteApi               = "/api/manage/delete"
	uploadApi               = "/upload"
	hfGetUrlApi             = "/upload/huggingface/getUploadUrl"
	hfCommitApi             = "/upload/huggingface/commitUpload"
	hfDirectThreshold int64 = 20 * 1024 * 1024
	fileSampleSize          = 512 // HF 申请上传地址时需提供文件前 512 字节的 Sample
)

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// doRequest 通用请求封装，包含重试和 API 错误解析
func (d *CFImgBed) doRequest(ctx context.Context, method, urlPath string, callback func(*resty.Request), resp interface{}) ([]byte, error) {
	maxRetries := 3
	for i := 0; i < maxRetries; i++ {
		req := d.client.R()
		req.SetContext(ctx)
		if callback != nil {
			callback(req)
		}
		if resp != nil {
			req.SetResult(resp)
		}

		res, err := req.Execute(method, urlPath)
		if err != nil {
			log.WithError(err).Warnf("request %s %s failed, attempt %d/%d", method, urlPath, i+1, maxRetries)
			if i < maxRetries-1 {
				if waitErr := sleepWithContext(ctx, time.Duration(i+1)*time.Second); waitErr != nil {
					return nil, waitErr
				}
				continue
			}
			return nil, err
		}

		// Retry on rate limit before attempting to interpret the body as an API error.
		if res.StatusCode() == 429 {
			if waitErr := sleepWithContext(ctx, time.Duration(i+1)*2*time.Second); waitErr != nil {
				return nil, waitErr
			}
			continue
		}

		body := res.Body()
		// Avoid re-unmarshaling large successful listing responses unless error keys are present.
		if res.IsError() || bytes.Contains(body, []byte(`"error"`)) || bytes.Contains(body, []byte(`"message"`)) {
			var apiErr apiError
			if err := utils.Json.Unmarshal(body, &apiErr); err == nil {
				if apiErr.Error != "" || apiErr.Message != "" {
					msg := apiErr.Error
					if msg == "" {
						msg = apiErr.Message
					}
					return nil, fmt.Errorf("API error: %s", msg)
				}
			}
		}

		if res.IsError() {
			return nil, fmt.Errorf("HTTP %d", res.StatusCode())
		}
		return body, nil
	}
	return nil, fmt.Errorf("max retries exceeded")
}
