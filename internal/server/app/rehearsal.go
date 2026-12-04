package app

import (
	"strings"

	"github.com/behzodhalil/yawl/internal/server/notify"
)

func RehearsalLocks(label, deployID string, locks []string, text string) notify.Message {
	m := svc(label, warn, "Release rehearsal", "Long locks", envWord(label)+" release holds long locks", text).
		AddCode("Service", label).Add("Locks", strings.Join(locks, " ")).
		Then("The deploy goes on. Check the release before it meets busy traffic.")
	return open(m, "Deploy log", SvcPath(label, "deploys", deployID))
}
