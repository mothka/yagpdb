// Package sesh_watch lets Sesh's messages trigger custom commands that opt in
// with a {{/* watchSesh */}} comment on its own line. Core YAGPDB ignores all
// bot messages, so this handler never runs a command twice.
package sesh_watch

import (
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/botlabs-gg/yagpdb/v2/bot"
	"github.com/botlabs-gg/yagpdb/v2/bot/eventsystem"
	"github.com/botlabs-gg/yagpdb/v2/commands"
	"github.com/botlabs-gg/yagpdb/v2/common"
	"github.com/botlabs-gg/yagpdb/v2/customcommands"
	"github.com/botlabs-gg/yagpdb/v2/customcommands/models"
	"github.com/botlabs-gg/yagpdb/v2/lib/discordgo"
	"github.com/botlabs-gg/yagpdb/v2/lib/dstate"
)

const botIDEnv = "SESH_BOT_ID"

// The marker has to be alone on its line.
var markerPattern = regexp.MustCompile(`(?m)^[ \t]*\{\{(?:- )?[ \t]*/\*[ \t]*watchSesh[ \t]*\*/[ \t]*(?: -)?\}\}[ \t]*\r?$`)

// Plugin runs opted-in custom commands on Sesh's messages.
type Plugin struct {
	seshID int64
}

func (p *Plugin) PluginInfo() *common.PluginInfo {
	return &common.PluginInfo{
		Name:     "Custom Sesh Watcher",
		SysName:  "custom_sesh_watch",
		Category: common.PluginCategoryMisc,
	}
}

var logger = common.GetPluginLogger(&Plugin{})

// RegisterPlugin is called from custom_plugins.RegisterPlugins.
func RegisterPlugin() {
	common.RegisterPlugin(&Plugin{})
}

var _ bot.BotInitHandler = (*Plugin)(nil)

// BotInit adds the message handler if SESH_BOT_ID is set.
func (p *Plugin) BotInit() {
	raw := strings.Trim(strings.TrimSpace(os.Getenv(botIDEnv)), `"'`)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		logger.Warnf("%s is missing or invalid; Sesh messages will not trigger custom commands", botIDEnv)
		return
	}
	p.seshID = id
	eventsystem.AddHandlerAsyncLastLegacy(p, bot.ConcurrentEventHandler(p.handleMessageCreate), eventsystem.EventMessageCreate)
}

func (p *Plugin) handleMessageCreate(evt *eventsystem.EventData) {
	msg := evt.MessageCreate().Message
	// Only Sesh's own messages, never webhook messages.
	if evt.GS == nil || msg.Author == nil || msg.Author.ID != p.seshID || msg.WebhookID != 0 || msg.Member == nil {
		return
	}
	cs := evt.CSOrThread()
	if cs == nil {
		return
	}
	if ok, _ := bot.BotHasPermissionGS(evt.GS, cs.ID, discordgo.PermissionSendMessages); !ok {
		return
	}

	log := logger.WithField("guild", evt.GS.ID)

	cmds, err := customcommands.BotCachedGetCommandsWithMessageTriggers(evt.GS.ID, evt.Context())
	if err != nil {
		log.WithError(err).Error("Failed fetching custom commands")
		return
	}
	// Filter first, so the database and member lookups below are skipped when
	// no command in this server has opted in.
	cmds = slices.DeleteFunc(slices.Clone(cmds), func(cmd *models.CustomCommand) bool { return !isMarked(cmd) })
	if len(cmds) == 0 {
		return
	}

	prefix, err := commands.GetCommandPrefixBotEvt(evt)
	if err != nil {
		log.WithError(err).Error("Failed getting the command prefix")
		return
	}

	member := dstate.MemberStateFromMember(msg.Member)
	member.GuildID = evt.GS.ID

	matched := matchCommands(cmds, prefix, common.ChannelOrThreadParentID(cs), member, msg)
	if limit := customcommands.CCActionExecLimit(evt.GS.ID); len(matched) > limit {
		matched = matched[:limit]
	}

	for _, m := range matched {
		err := customcommands.ExecuteCustomCommandFromMessage(evt.GS, m.CC, member, cs, m.Args, m.Stripped, msg, false)
		if err != nil {
			log.WithField("cc_id", m.CC.LocalID).WithError(err).Error("Error executing custom command")
		}
	}
}

func isMarked(cmd *models.CustomCommand) bool {
	return slices.ContainsFunc(cmd.Responses, markerPattern.MatchString)
}

// matchCommands mirrors the unexported matchMessageTriggers in
// customcommands/handle_text.go. Check it again after updating YAGPDB.
func matchCommands(cmds []*models.CustomCommand, prefix string, channelID int64, ms *dstate.MemberState, msg *discordgo.Message) []*customcommands.TriggeredCC {
	var matched []*customcommands.TriggeredCC
	for _, cmd := range cmds {
		if cmd.Disabled || !customcommands.CmdRunsInChannel(cmd, channelID) || !customcommands.CmdRunsForUser(cmd, ms) ||
			(cmd.R != nil && cmd.R.Group != nil && cmd.R.Group.Disabled) {
			continue
		}
		content := msg.Content
		switch customcommands.CommandTriggerType(cmd.TriggerType) {
		case customcommands.CommandTriggerContains, customcommands.CommandTriggerRegex:
			content = strings.Join(msg.GetMessageContents(), " ")
		}
		if ok, stripped, args := customcommands.CheckMatch(prefix, cmd, content); ok {
			matched = append(matched, &customcommands.TriggeredCC{CC: cmd, Args: args, Stripped: stripped})
		}
	}

	// Same order as core: non-regex triggers first, then by command ID.
	sort.Slice(matched, func(i, j int) bool {
		a, b := matched[i].CC, matched[j].CC
		aRegex := a.TriggerType == int(customcommands.CommandTriggerRegex)
		bRegex := b.TriggerType == int(customcommands.CommandTriggerRegex)
		if aRegex != bRegex {
			return bRegex
		}
		return a.LocalID < b.LocalID
	})
	return matched
}
