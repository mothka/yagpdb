package sesh_watch

import (
	"testing"

	"github.com/botlabs-gg/yagpdb/v2/customcommands"
	"github.com/botlabs-gg/yagpdb/v2/customcommands/models"
	"github.com/botlabs-gg/yagpdb/v2/lib/discordgo"
	"github.com/botlabs-gg/yagpdb/v2/lib/dstate"
)

func TestMarker(t *testing.T) {
	for source, want := range map[string]bool{
		"{{/* watchSesh */}}":                         true,
		"{{/* header */}}\r\n{{/* watchSesh */}}\r\n": true,
		"  {{- /*watchSesh*/ -}}  \nhi":               true,
		"{{/* add watchSesh here */}}":                false,
		`{{ "{{/* watchSesh */}}" }}`:                 false,
		"text {{/* watchSesh */}}":                    false,
		"":                                            false,
	} {
		if got := isMarked(&models.CustomCommand{Responses: []string{source}}); got != want {
			t.Errorf("isMarked(%q) = %v, want %v", source, got, want)
		}
	}
}

func TestMatchCommandsOrderAndFilters(t *testing.T) {
	command := func(id int64, trigger customcommands.CommandTriggerType, text string) *models.CustomCommand {
		return &models.CustomCommand{LocalID: id, TriggerType: int(trigger), TextTrigger: text}
	}
	disabled := command(4, customcommands.CommandTriggerContains, "event")
	disabled.Disabled = true
	cmds := []*models.CustomCommand{
		command(1, customcommands.CommandTriggerRegex, `\A`),
		command(3, customcommands.CommandTriggerContains, "event"),
		command(2, customcommands.CommandTriggerContains, "nothing"),
		disabled,
	}

	ms := &dstate.MemberState{Member: &dstate.MemberFields{}}
	matched := matchCommands(cmds, "-", 1, ms, &discordgo.Message{Content: "new event"})

	if len(matched) != 2 || matched[0].CC.LocalID != 3 || matched[1].CC.LocalID != 1 {
		t.Fatalf("unexpected matches: %v", matched)
	}
}
