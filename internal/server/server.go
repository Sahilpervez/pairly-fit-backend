package server

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/middleware"
	"github.com/pairly/fit-backend/internal/supabase"
	"gorm.io/gorm"

	_ "github.com/pairly/fit-backend/docs"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
)

type Server struct {
	cfg      *config.Config
	db       *gorm.DB
	log      *slog.Logger
	supabase *supabase.Client
	router   *gin.Engine
	http     *http.Server
}

type Options struct {
	Config   *config.Config
	DB       *gorm.DB
	Log      *slog.Logger
	Supabase *supabase.Client
}

func New(opts Options) *Server {
	if opts.Config.App.Env == "production" {
		gin.SetMode(gin.ReleaseMode)
	}

	router := gin.New()
	s := &Server{
		cfg:      opts.Config,
		db:       opts.DB,
		log:      opts.Log,
		supabase: opts.Supabase,
		router:   router,
	}

	s.registerMiddleware()
	s.registerBaseRoutes()

	s.http = &http.Server{
		Addr:              ":" + opts.Config.App.Port,
		Handler:           router,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		ReadHeaderTimeout: 5 * time.Second,
	}

	return s
}

func (s *Server) registerMiddleware() {
	s.router.Use(
		middleware.Recovery(s.log),
		middleware.RequestID(),
		middleware.CORS(s.cfg.App.AllowedOrigins),
		middleware.SlogRequestLogger(s.log),
	)
}

func (s *Server) registerBaseRoutes() {
	s.router.GET("/healthz", s.handleHealthz)
	s.router.GET("/readyz", s.handleReadyz)
	s.router.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler))
}

// RegisterV1Routes mounts domain routes under /api/v1.
func (s *Server) RegisterV1Routes(fn func(rg *gin.RouterGroup)) {
	v1 := s.router.Group("/api/v1")
	fn(v1)
}

// RegisterPublicWellKnown mounts routes at the root (/) of the server, outside /api/v1.
// Use for RFC 8615 well-known URIs such as /.well-known/jwks.json.
func (s *Server) RegisterPublicWellKnown(fn func(rg *gin.RouterGroup)) {
	root := s.router.Group("")
	fn(root)
}

// @Summary      Health check
// @Description  Returns 200 if the server is running
// @Tags         health
// @Produce      json
// @Success      200  {object}  map[string]string
// @Router       /healthz [get]
func (s *Server) handleHealthz(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

// @Summary      Readiness check
// @Description  Returns 200 if the server and its dependencies are ready
// @Tags         health
// @Produce      json
// @Success      200  {object}  map[string]string
// @Failure      503  {object}  map[string]string
// @Router       /readyz [get]
func (s *Server) handleReadyz(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()

	sqlDB, err := s.db.DB()
	if err != nil || sqlDB.PingContext(ctx) != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"status": "unhealthy",
			"checks": gin.H{"database": "unhealthy"},
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"status": "ok",
		"checks": gin.H{"database": "ok"},
	})
}

func (s *Server) Start() error {
	s.log.Info("starting server", "addr", s.http.Addr)
	return s.http.ListenAndServe()
}

func (s *Server) Shutdown(ctx context.Context) error {
	return s.http.Shutdown(ctx)
}
