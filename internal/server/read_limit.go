package server

import (
	"github.com/gin-gonic/gin"
	"strconv"
	"time"
)

const maxOrderIDBytes = 128

func (h *Handlers) LimitPublicRead(c *gin.Context) {
	no := c.Param("trade_no")
	if no == "" {
		no = c.Query("order_id")
	}
	if len(no) > maxOrderIDBytes {
		c.AbortWithStatusJSON(400, gin.H{"code": 1, "msg": "付款链接中的订单号无效，请从商城订单页重新打开收银台"})
		return
	}
	if h.readLimit == nil {
		c.Next()
		return
	}
	ip := c.ClientIP()
	now := time.Now()
	for _, rule := range []struct {
		key   string
		limit int
	}{{"read-ip:" + ip, 3000}, {"read-order:" + ip + ":" + no, 60}} {
		if ok, retry := h.readLimit.allow(rule.key, rule.limit, now); !ok {
			c.Header("Retry-After", strconv.Itoa(retry))
			c.AbortWithStatusJSON(429, gin.H{"code": 1, "msg": "查询订单状态过于频繁，请稍后再试"})
			return
		}
	}
	c.Next()
}
