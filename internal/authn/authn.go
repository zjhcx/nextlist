package authn

import (
	"context"
	"fmt"
	"net/url"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/go-webauthn/webauthn/webauthn"
)

func NewAuthnInstance(ctx context.Context) (*webauthn.WebAuthn, error) {
	siteUrl, err := url.Parse(conf.GetApiUrl(ctx))
	if err != nil {
		return nil, err
	}
	return webauthn.New(&webauthn.Config{
		RPDisplayName: setting.GetStr(conf.SiteTitle),
		RPID:          siteUrl.Hostname(),
		RPOrigins:     []string{fmt.Sprintf("%s://%s", siteUrl.Scheme, siteUrl.Host)},
	})
}
