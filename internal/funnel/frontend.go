package funnel

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

func (a *App) frontendPage(c *gin.Context, prefix string) {
	if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
		c.Header("Allow", "GET, HEAD")
		fail(c, http.StatusMethodNotAllowed, "Method not allowed.")
		return
	}
	body, err := os.ReadFile(filepath.Join(a.dist, "index.html"))
	if err != nil {
		fail(c, http.StatusNotFound, "Frontend not found.")
		return
	}
	page := strings.NewReplacer(`src="./`, `src="`+prefix, `href="./`, `href="`+prefix).Replace(string(body))
	c.Header("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self'; font-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Header("Content-Length", strconv.Itoa(len(page)))
	if c.Request.Method == http.MethodHead {
		c.Status(http.StatusOK)
		return
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(page))
}

func (a *App) widgetAsset(c *gin.Context, name string) {
	if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
		c.Header("Allow", "GET, HEAD")
		fail(c, http.StatusMethodNotAllowed, "Method not allowed.")
		return
	}
	if strings.Contains(name, `\`) || filepath.ToSlash(filepath.Clean(name)) != name || !strings.HasPrefix(name, "assets/") && name != "favicon.svg" {
		fail(c, http.StatusNotFound, "Widget asset not found.")
		return
	}
	file, err := os.OpenInRoot(a.dist, name)
	if err != nil {
		fail(c, http.StatusNotFound, "Widget asset not found.")
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		fail(c, http.StatusNotFound, "Widget asset not found.")
		return
	}
	http.ServeContent(c.Writer, c.Request, name, info.ModTime(), file)
}
