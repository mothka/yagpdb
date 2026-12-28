package sesh_watch

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/botlabs-gg/yagpdb/v2/common"
	"github.com/botlabs-gg/yagpdb/v2/common/templates"
	"github.com/botlabs-gg/yagpdb/v2/lib/discordgo"
)

// .SeshUser is Sesh's user object in custom commands, like .BotUser.

var seshUserCache struct {
	sync.Mutex
	user    *discordgo.User
	lastTry time.Time
}

func init() {
	templates.RegisterSetupFunc(func(ctx *templates.Context) {
		if ctx.GS == nil {
			return
		}
		if user := seshUser(); user != nil {
			ctx.Data["SeshUser"] = user
		}
	})
}

// seshUser fetches Sesh's user once and caches it. A failed fetch is retried
// after a minute.
func seshUser() *discordgo.User {
	seshUserCache.Lock()
	defer seshUserCache.Unlock()

	if seshUserCache.user != nil || common.BotSession == nil || time.Since(seshUserCache.lastTry) < time.Minute {
		return seshUserCache.user
	}
	seshUserCache.lastTry = time.Now()

	id, err := strconv.ParseInt(strings.Trim(strings.TrimSpace(os.Getenv(botIDEnv)), `"'`), 10, 64)
	if err != nil || id <= 0 {
		return nil
	}
	user, err := common.BotSession.User(id)
	if err != nil {
		logger.WithError(err).Warn("Could not fetch the Sesh user for .SeshUser")
		return nil
	}
	seshUserCache.user = user
	return user
}
