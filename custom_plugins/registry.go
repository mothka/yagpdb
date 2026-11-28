// Package custom_plugins registers all custom YAGPDB plugins.
package custom_plugins

import (
	"github.com/botlabs-gg/yagpdb/v2/custom_plugins/naturaltime"
)

func RegisterPlugins() {
	naturaltime.RegisterPlugin()
}
