package funnel

import "github.com/gin-gonic/gin"

func (a *App) connectionUsage(c *gin.Context, id string) {
	state := a.store.read()
	if _, ok := state.Connections[id]; !ok {
		fail(c, 404, "Connection not found.")
		return
	}
	pick := func(series map[string]DailyUsage) map[string]DailyUsage {
		result := map[string]DailyUsage{}
		for key, value := range series {
			if value.ConnectionID == id {
				result[key] = value
			}
		}
		return result
	}
	c.JSON(200, gin.H{"daily": pick(state.ConnectionDaily), "hourly": pick(state.ConnectionHourly), "trackingAt": state.ConnectionTracking[id]})
}
