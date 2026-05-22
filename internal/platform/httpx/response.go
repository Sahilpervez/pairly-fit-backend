package httpx

import "github.com/gin-gonic/gin"

type envelope struct {
	Data any `json:"data,omitempty"`
	Meta any `json:"meta,omitempty"`
}

type PaginationMeta struct {
	NextCursor string `json:"next_cursor,omitempty"`
	HasMore    bool   `json:"has_more"`
	Total      int64  `json:"total,omitempty"`
}

func OK(c *gin.Context, data any) {
	c.JSON(200, envelope{Data: data})
}

func Created(c *gin.Context, data any) {
	c.JSON(201, envelope{Data: data})
}

func NoContent(c *gin.Context) {
	c.Status(204)
}

func Paginated(c *gin.Context, data any, meta PaginationMeta) {
	c.JSON(200, envelope{Data: data, Meta: meta})
}
