package bootstrap

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/cmd/flags"
	"github.com/OpenListTeam/OpenList/v4/internal/bootstrap/data"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/fs"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/OpenListTeam/OpenList/v4/server"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/OpenListTeam/OpenList/v4/server/middlewares"
	"github.com/OpenListTeam/sftpd-openlist"
	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/middlewares/server/recovery"
	hertzserver "github.com/cloudwego/hertz/pkg/app/server"
	hertzconfig "github.com/cloudwego/hertz/pkg/common/config"
	"github.com/cloudwego/hertz/pkg/common/hlog"
	ftpserver "github.com/fclairamb/ftpserverlib"
	"github.com/google/uuid"
	"github.com/quic-go/quic-go/http3"
	log "github.com/sirupsen/logrus"
)

func Init() {
	InitConfig()
	Log()
	InitDB()
	data.InitData()
	InitStreamLimit()
	InitIndex()
	InitUpgradePatch()
}

func Release() {
	db.Close()
}

var (
	running      bool
	httpSrv      *hertzserver.Hertz
	httpRunning  bool
	httpsSrv     *hertzserver.Hertz
	httpsRunning bool
	unixSrv      *hertzserver.Hertz
	unixRunning  bool
	quicSrv      *http3.Server
	quicRunning  bool
	s3Srv        *hertzserver.Hertz
	s3Running    bool
	ftpDriver    *server.FtpMainDriver
	ftpServer    *ftpserver.FtpServer
	ftpRunning   bool
	sftpDriver   *server.SftpDriver
	sftpServer   *sftpd.SftpServer
	sftpRunning  bool
)

// Called by OpenList-Mobile
func IsRunning(t string) bool {
	switch t {
	case "http":
		return httpRunning
	case "https":
		return httpsRunning
	case "unix":
		return unixRunning
	case "quic":
		return quicRunning
	case "s3":
		return s3Running
	case "sftp":
		return sftpRunning
	case "ftp":
		return ftpRunning
	}
	return running
}

func newHertzEngine(opts ...hertzconfig.Option) *hertzserver.Hertz {
	if !flags.Debug && !flags.Dev {
		hlog.SetLevel(hlog.LevelError)
	}
	p := conf.ActiveRuntimeProfile()
	baseOpts := []hertzconfig.Option{
		hertzserver.WithStreamBody(true),
		hertzserver.WithDisablePrintRoute(true),
	}
	if p.HertzMaxKeepBodySize > 0 {
		baseOpts = append(baseOpts, hertzserver.WithMaxKeepBodySize(p.HertzMaxKeepBodySize))
	}
	if p.HertzReadBufferSize > 0 {
		baseOpts = append(baseOpts, hertzserver.WithReadBufferSize(p.HertzReadBufferSize))
	}
	if p.IdleResourceTTL > 0 {
		baseOpts = append(baseOpts, hertzserver.WithKeepAliveTimeout(p.IdleResourceTTL))
	}
	baseOpts = append(baseOpts, opts...)
	h := hertzserver.New(baseOpts...)
	if conf.Conf != nil {
		if resolver, err := common.NewClientIPResolver(conf.Conf.TrustedProxies, conf.Conf.ClientIPHeader); err != nil {
			log.Errorf("invalid trusted_proxies config, falling back to direct remote IP: %v", err)
			if fallback, ferr := common.NewClientIPResolver(nil, ""); ferr == nil {
				h.Engine.SetClientIPFunc(fallback)
			}
		} else {
			h.Engine.SetClientIPFunc(resolver)
		}
	}
	if conf.Conf.Log.Filter.Enable {
		h.Use(middlewares.FilteredLogger())
	} else if conf.Conf.Log.Enable {
		h.Use(middlewares.AccessLogger())
	}
	h.Use(recovery.Recovery(recovery.WithRecoveryHandler(func(ctx context.Context, c *app.RequestContext, err interface{}, stack []byte) {
		log.StandardLogger().Errorf("[PANIC] %v\n%s", err, stack)
		c.AbortWithStatus(http.StatusInternalServerError)
	})))
	return h
}

func loadTLSConfig() (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(conf.Conf.Scheme.CertFile, conf.Conf.Scheme.KeyFile)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}, nil
}

func Start() {
	if conf.Conf.DelayedStart != 0 {
		utils.Log.Infof("delayed start for %d seconds", conf.Conf.DelayedStart)
		time.Sleep(time.Duration(conf.Conf.DelayedStart) * time.Second)
	}
	InitOfflineDownloadTools()
	LoadStorages()
	InitTaskManager()

	if conf.Conf.Scheme.HttpPort != -1 {
		httpBase := fmt.Sprintf("%s:%d", conf.Conf.Scheme.Address, conf.Conf.Scheme.HttpPort)
		fmt.Printf("start HTTP server (Hertz) @ %s\n", httpBase)
		utils.Log.Infof("start HTTP server (Hertz) @ %s", httpBase)
		opts := []hertzconfig.Option{hertzserver.WithHostPorts(httpBase)}
		if conf.Conf.Scheme.EnableH2c {
			opts = append(opts, hertzserver.WithH2C(true))
		}
		httpSrv = newHertzEngine(opts...)
		server.Init(httpSrv)
		go func() {
			httpRunning = true
			err := httpSrv.Run()
			httpRunning = false
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				handleEndpointStartFailedHooks("http", err)
				utils.Log.Errorf("failed to start http: %s", err.Error())
			} else {
				handleEndpointShutdownHooks("http")
			}
		}()
	}
	if conf.Conf.Scheme.HttpsPort != -1 {
		httpsBase := fmt.Sprintf("%s:%d", conf.Conf.Scheme.Address, conf.Conf.Scheme.HttpsPort)
		fmt.Printf("start HTTPS server (Hertz) @ %s\n", httpsBase)
		utils.Log.Infof("start HTTPS server (Hertz) @ %s", httpsBase)
		tlsCfg, err := loadTLSConfig()
		if err != nil {
			handleEndpointStartFailedHooks("https", err)
			utils.Log.Errorf("failed to load tls cert/key: %s", err.Error())
		} else {
			httpsSrv = newHertzEngine(
				hertzserver.WithHostPorts(httpsBase),
				hertzserver.WithTLS(tlsCfg),
			)
			if conf.Conf.Scheme.EnableH3 {
				port := conf.Conf.Scheme.HttpsPort
				httpsSrv.Use(func(ctx context.Context, c *app.RequestContext) {
					c.Header("Alt-Svc", fmt.Sprintf("h3=\":%d\"; ma=86400", port))
					c.Next(ctx)
				})
			}
			server.Init(httpsSrv)
			go func() {
				httpsRunning = true
				err := httpsSrv.Run()
				httpsRunning = false
				if err != nil && !errors.Is(err, http.ErrServerClosed) {
					handleEndpointStartFailedHooks("https", err)
					utils.Log.Errorf("failed to start https: %s", err.Error())
				} else {
					handleEndpointShutdownHooks("https")
				}
			}()
		}
		if conf.Conf.Scheme.EnableH3 {
			utils.Log.Warn("HTTP/3 (quic-go) is not yet wired to the Hertz engine; continuing with HTTPS only")
		}
	}
	if conf.Conf.Scheme.UnixFile != "" {
		fmt.Printf("start unix server (Hertz) @ %s\n", conf.Conf.Scheme.UnixFile)
		utils.Log.Infof("start unix server (Hertz) @ %s", conf.Conf.Scheme.UnixFile)
		listener, err := net.Listen("unix", conf.Conf.Scheme.UnixFile)
		if err != nil {
			utils.Log.Errorf("failed to listen unix: %+v", err)
		} else {
			mode, err := strconv.ParseUint(conf.Conf.Scheme.UnixFilePerm, 8, 32)
			if err != nil {
				utils.Log.Errorf("failed to parse socket file permission: %+v", err)
			} else if err = os.Chmod(conf.Conf.Scheme.UnixFile, os.FileMode(mode)); err != nil {
				utils.Log.Errorf("failed to chmod socket file: %+v", err)
			}
			unixSrv = newHertzEngine(hertzserver.WithListener(listener))
			server.Init(unixSrv)
			go func() {
				unixRunning = true
				err := unixSrv.Run()
				unixRunning = false
				if err != nil && !errors.Is(err, http.ErrServerClosed) {
					handleEndpointStartFailedHooks("unix", err)
					utils.Log.Errorf("failed to start unix: %s", err.Error())
				} else {
					handleEndpointShutdownHooks("unix")
				}
			}()
		}
	}
	if conf.Conf.S3.Port != -1 && conf.Conf.S3.Enable {
		s3Base := fmt.Sprintf("%s:%d", conf.Conf.Scheme.Address, conf.Conf.S3.Port)
		fmt.Printf("start S3 server (Hertz) @ %s\n", s3Base)
		utils.Log.Infof("start S3 server (Hertz) @ %s", s3Base)
		opts := []hertzconfig.Option{hertzserver.WithHostPorts(s3Base)}
		var tlsErr error
		if conf.Conf.S3.SSL {
			tlsCfg, err := loadTLSConfig()
			if err != nil {
				tlsErr = err
				handleEndpointStartFailedHooks("s3", err)
				utils.Log.Errorf("failed to load tls cert/key for s3: %s", err.Error())
			} else {
				opts = append(opts, hertzserver.WithTLS(tlsCfg))
			}
		}
		if tlsErr == nil {
			s3Srv = newHertzEngine(opts...)
			server.InitS3(s3Srv)
			go func() {
				s3Running = true
				err := s3Srv.Run()
				s3Running = false
				if err != nil && !errors.Is(err, http.ErrServerClosed) {
					handleEndpointStartFailedHooks("s3", err)
					utils.Log.Errorf("failed to start s3 server: %s", err.Error())
				} else {
					handleEndpointShutdownHooks("s3")
				}
			}()
		}
	}
	if conf.Conf.FTP.Listen != "" && conf.Conf.FTP.Enable {
		var err error
		ftpDriver, err = server.NewMainDriver()
		if err != nil {
			utils.Log.Errorf("failed to start ftp driver: %s", err.Error())
		} else {
			fmt.Printf("start ftp server on %s\n", conf.Conf.FTP.Listen)
			utils.Log.Infof("start ftp server on %s", conf.Conf.FTP.Listen)
			go func() {
				ftpServer = ftpserver.NewFtpServer(ftpDriver)
				ftpRunning = true
				err = ftpServer.ListenAndServe()
				ftpRunning = false
				if err != nil {
					handleEndpointStartFailedHooks("ftp", err)
					utils.Log.Errorf("problem ftp server listening: %s", err.Error())
				} else {
					handleEndpointShutdownHooks("ftp")
				}
			}()
		}
	}
	if conf.Conf.SFTP.Listen != "" && conf.Conf.SFTP.Enable {
		var err error
		sftpDriver, err = server.NewSftpDriver()
		if err != nil {
			utils.Log.Errorf("failed to start sftp driver: %s", err.Error())
		} else {
			fmt.Printf("start sftp server on %s", conf.Conf.SFTP.Listen)
			utils.Log.Infof("start sftp server on %s", conf.Conf.SFTP.Listen)
			go func() {
				sftpServer = sftpd.NewSftpServer(sftpDriver)
				sftpRunning = true
				err = sftpServer.RunServer()
				sftpRunning = false
				if err != nil {
					handleEndpointStartFailedHooks("sftp", err)
					utils.Log.Errorf("problem sftp server listening: %s", err.Error())
				} else {
					handleEndpointShutdownHooks("sftp")
				}
			}()
		}
	}
	running = true
}

func Shutdown(timeout time.Duration) {
	utils.Log.Println("Shutdown server...")
	fs.ArchiveContentUploadTaskManager.RemoveAll()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var wg sync.WaitGroup
	if httpSrv != nil && conf.Conf.Scheme.HttpPort != -1 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := httpSrv.Shutdown(ctx); err != nil {
				utils.Log.Error("HTTP server shutdown err: ", err)
			}
			httpSrv = nil
		}()
	}
	if httpsSrv != nil && conf.Conf.Scheme.HttpsPort != -1 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := httpsSrv.Shutdown(ctx); err != nil {
				utils.Log.Error("HTTPS server shutdown err: ", err)
			}
			httpsSrv = nil
		}()
		if quicSrv != nil && conf.Conf.Scheme.EnableH3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := quicSrv.Shutdown(ctx); err != nil {
					utils.Log.Error("HTTP3 (quic) server shutdown err: ", err)
				}
				quicSrv = nil
			}()
		}
	}
	if unixSrv != nil && conf.Conf.Scheme.UnixFile != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := unixSrv.Shutdown(ctx); err != nil {
				utils.Log.Error("Unix server shutdown err: ", err)
			}
			unixSrv = nil
		}()
	}
	if s3Srv != nil && conf.Conf.S3.Port != -1 && conf.Conf.S3.Enable {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s3Srv.Shutdown(ctx); err != nil {
				utils.Log.Error("S3 server shutdown err: ", err)
			}
			s3Srv = nil
		}()
	}
	if conf.Conf.FTP.Listen != "" && conf.Conf.FTP.Enable && ftpServer != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ftpDriver != nil {
				ftpDriver.Stop()
				ftpDriver = nil
			}
			if err := ftpServer.Stop(); err != nil {
				utils.Log.Error("FTP server shutdown err: ", err)
			}
			ftpServer = nil
		}()
	}
	if conf.Conf.SFTP.Listen != "" && conf.Conf.SFTP.Enable && sftpServer != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := sftpServer.Close(); err != nil {
				utils.Log.Error("SFTP server shutdown err: ", err)
			}
			sftpServer = nil
			sftpDriver = nil
		}()
	}
	wg.Wait()
	utils.Log.Println("Server exit")
	running = false
}

type EndpointStartFailedHook func(string, string)

type EndpointShutdownHook func(string)

var (
	endpointStartFailedHooks map[string]EndpointStartFailedHook
	endpointShutdownHooks    map[string]EndpointShutdownHook
)

func RegisterEndpointStartFailedHook(hook EndpointStartFailedHook) string {
	id := uuid.NewString()
	endpointStartFailedHooks[id] = hook
	return id
}

func RemoveEndpointStartFailedHook(id string) {
	delete(endpointStartFailedHooks, id)
}

func RegisterEndpointShutdownHook(hook EndpointShutdownHook) string {
	id := uuid.NewString()
	endpointShutdownHooks[id] = hook
	return id
}

func RemoveEndpointShutdownHook(id string) {
	delete(endpointShutdownHooks, id)
}

func handleEndpointStartFailedHooks(t string, err error) {
	for _, hook := range endpointStartFailedHooks {
		hook(t, err.Error())
	}
}

func handleEndpointShutdownHooks(t string) {
	for _, hook := range endpointShutdownHooks {
		hook(t)
	}
}

func init() {
	endpointShutdownHooks = make(map[string]EndpointShutdownHook)
	endpointStartFailedHooks = make(map[string]EndpointStartFailedHook)
}
