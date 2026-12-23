package middlewares

import (
	"context"
	"net/netip"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/cloudwego/hertz/pkg/app"
	log "github.com/sirupsen/logrus"
)

type filter struct {
	CIDR   *netip.Prefix `json:"cidr,omitempty"`
	Path   *string       `json:"path,omitempty"`
	Method *string       `json:"method,omitempty"`
}

var filterList []*filter

func initFilterList() {
	filterList = nil
	for _, s := range conf.Conf.Log.Filter.Filters {
		f := new(filter)

		if s.CIDR != "" {
			cidr, err := netip.ParsePrefix(s.CIDR)
			if err != nil {
				log.Errorf("failed to parse CIDR %s: %v", s.CIDR, err)
				continue
			}
			f.CIDR = &cidr
		}

		if s.Path != "" {
			pathVal := s.Path
			f.Path = &pathVal
		}

		if s.Method != "" {
			methodVal := s.Method
			f.Method = &methodVal
		}

		if f.CIDR == nil && f.Path == nil && f.Method == nil {
			log.Warnf("filter %+v is empty, skipping", s)
			continue
		}

		filterList = append(filterList, f)
		log.Debugf("added filter: %+v", f)
	}

	log.Infof("Loaded %d log filters.", len(filterList))
}

func skiperDecider(c *app.RequestContext) bool {
	reqPath := string(c.URI().Path())
	reqMethod := string(c.Request.Method())
	for _, f := range filterList {
		if f.CIDR != nil {
			cip, err := netip.ParseAddr(c.ClientIP())
			if err != nil || !f.CIDR.Contains(cip) {
				continue
			}
		}

		if f.Path != nil {
			if (*f.Path)[0] == '/' {
				if !strings.HasPrefix(reqPath, *f.Path) {
					continue
				}
			} else {
				if !strings.Contains(reqPath, "/"+*f.Path) {
					continue
				}
			}
		}

		if f.Method != nil {
			if *f.Method != reqMethod {
				continue
			}
		}

		return true
	}

	return false
}

// AccessLogger logs requests to logrus standard output, optionally skipping
// requests matched by filterList.
func AccessLogger() app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		start := time.Now()
		c.Next(ctx)
		if len(filterList) > 0 && skiperDecider(c) {
			return
		}
		latency := time.Since(start)
		log.StandardLogger().Infof("[HERTZ] %d | %13v | %15s | %-7s %q",
			c.Response.StatusCode(),
			latency,
			c.ClientIP(),
			string(c.Request.Method()),
			string(c.Request.RequestURI()),
		)
	}
}

func FilteredLogger() app.HandlerFunc {
	initFilterList()
	return AccessLogger()
}
