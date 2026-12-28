// Package custom_plugins registers all custom YAGPDB plugins.
package custom_plugins

import (
	"github.com/botlabs-gg/yagpdb/v2/custom_plugins/naturaltime"
	"github.com/botlabs-gg/yagpdb/v2/custom_plugins/sesh_functions"
	"github.com/botlabs-gg/yagpdb/v2/custom_plugins/sesh_watch"
)

func RegisterPlugins() {
	naturaltime.RegisterPlugin()
	sesh_functions.RegisterPlugin()
	sesh_watch.RegisterPlugin()
}
