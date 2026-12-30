package httpapi

import (
	"embed"
	"fmt"
	"io/fs"
	"net/http"

	"github.com/gin-gonic/gin"
)

const embeddedWebDistDir = "web_dist"

//go:embed web_dist
var embeddedWebDist embed.FS

func registerEmbeddedWebRoutes(router *gin.Engine) error {
	webFS, err := fs.Sub(embeddedWebDist, embeddedWebDistDir)
	if err != nil {
		return fmt.Errorf("failed to load embedded web dist: %w", err)
	}
	registerWebRoutes(router, webFS)
	return nil
}

func registerWebRoutes(router *gin.Engine, webFS fs.FS) {
	fileServer := http.FileServer(http.FS(webFS))

	router.GET("/", gin.WrapH(fileServer))
	router.HEAD("/", gin.WrapH(fileServer))
	router.GET("/favicon.ico", gin.WrapH(fileServer))
	router.GET("/onlyboxes.avif", gin.WrapH(fileServer))
	router.GET("/assets/*filepath", gin.WrapH(fileServer))
	router.GET("/static/*filepath", gin.WrapH(fileServer))
	router.HEAD("/static/*filepath", gin.WrapH(fileServer))

	router.NoRoute(func(c *gin.Context) {
		c.Status(http.StatusNotFound)
	})
}
