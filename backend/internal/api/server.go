package api

import (
	"fmt"
	"log"
	"runtime"
	"runtime/debug"
	"time"

	"maps/backend/internal/api/pages"
	"maps/backend/internal/api/routes"
	"maps/backend/internal/engine"
	"maps/backend/internal/osm"
	"maps/backend/internal/utils"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
)

func StartApi(engine engine.Engine) {
	go func() {
		t0 := time.Now()
		log.Println("[osm] Background initialization started...")
		osm.EnsureLoaded()
		osm.EnsureIndoorLoaded()
		runtime.GC()
		debug.FreeOSMemory()
		log.Printf("[osm] Background initialization ready in %s (%s)",
			time.Since(t0).Round(100*time.Millisecond), utils.FormatMemorySummary())
		fmt.Printf("[ready] Backend fully initialized and serving on :4021 (%s)\n", utils.FormatMemorySummary())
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

	fmt.Printf("[api] Listening and serving HTTP on :4021 (OSM warmup running in background | %s)\n", utils.FormatMemorySummary())
	if err := router.Run(":4021"); err != nil {
		log.Fatalf("[api] server stopped with error: %v", err)
	}
}
