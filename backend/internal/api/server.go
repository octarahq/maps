package api

import (
	"runtime"
	"runtime/debug"

	"maps/backend/internal/api/pages"
	"maps/backend/internal/api/routes"
	"maps/backend/internal/engine"
	"maps/backend/internal/osm"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
)

func StartApi(engine engine.Engine) {
	go func() {
		osm.EnsureLoaded()
		osm.EnsureIndoorLoaded()
		runtime.GC()
		debug.FreeOSMemory()
	}()
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(gin.Recovery())
	router.Use(cors.Default())

	pages.Register(router, engine)

	router.Static("/images", "./data/images")
	router.Static("/data/images", "./data/images")

	api := router.Group("/api")
	{
		api.Use(func(ctx *gin.Context) {
			ctx.Next()
		})

		for _, route := range routes.ApiRoutes {
			api.Handle(route.Method, route.Path, func(ctx *gin.Context) {
				route.Handler(ctx, engine)
			})
		}
	}

	router.Run(":4021")
}
