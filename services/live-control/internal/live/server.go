package live

import (
	"mime"
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/lukalopusina/webhook-platform/platform/httpx"
)

// Server is the HTTP API behind the web page.
type Server struct {
	Collector *Collector
	Generator *Generator
	Instances *Instances
	Samples   *Samples
	Repeater  *Repeater
}

func (s *Server) Register(e *echo.Echo) {
	e.GET("/state", s.state)
	e.GET("/samples/:kind", s.samples)
	e.GET("/responses", s.responses)
	e.PUT("/load", s.putLoad, requireJSON)
	e.POST("/instances/:id/:action", s.act, requireJSON)
	e.POST("/events/repeat", s.repeat, requireJSON)
}

// requireJSON keeps other websites open in the same browser from switching
// instances: a browser sends this content type across origins only after a
// CORS preflight, which nothing here answers.
func requireJSON(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		if t, _, _ := mime.ParseMediaType(c.Request().Header.Get("Content-Type")); t != "application/json" {
			return httpx.NewError(http.StatusUnsupportedMediaType, "json_required", "Content-Type must be application/json")
		}
		return next(c)
	}
}

func (s *Server) state(c *echo.Context) error {
	s.Generator.Watch()
	return c.JSON(http.StatusOK, s.Collector.State())
}

func (s *Server) samples(c *echo.Context) error {
	rows, err := s.Samples.Get(c.Request().Context(), c.Param("kind"), Filter{
		Merchant: c.QueryParam("merchant"), Status: c.QueryParam("status"), Event: c.QueryParam("event"),
		Limit: httpx.QueryInt(c, "limit", defaultSamples, 1, maxSamples),
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, rows)
}

func (s *Server) responses(c *echo.Context) error {
	return c.JSON(http.StatusOK, s.Generator.Responses())
}

func (s *Server) putLoad(c *echo.Context) error {
	var p LoadPatch
	if err := httpx.DecodeJSON(c, &p); err != nil {
		return err
	}
	if err := s.Generator.Apply(p); err != nil {
		return err
	}
	return c.JSON(http.StatusOK, s.Generator.Snapshot())
}

func (s *Server) act(c *echo.Context) error {
	if err := s.Instances.Act(c.Request().Context(), c.Param("id"), c.Param("action")); err != nil {
		return err
	}
	return c.NoContent(http.StatusAccepted)
}

func (s *Server) repeat(c *echo.Context) error {
	id, err := s.Repeater.Repeat(c.Request().Context())
	if err != nil {
		return err
	}
	return c.JSON(http.StatusAccepted, map[string]string{"event_id": id})
}
