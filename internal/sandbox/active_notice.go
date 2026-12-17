package sandbox

const (
	// The approved Windows active notice names the documented diagnostic-event
	// scope and links the section that explains it.
	activeNoticeBase = "sandbox active (Microsoft MXC). MXC documents required diagnostic events that exclude commands, paths and output; see docs/user/sandboxing.md#windows"
	// Permissions.docker defaults to false, which the Windows backend cannot
	// honour, so the notice discloses the limit instead of claiming isolation.
	activeNoticeDockerLimit = "Docker access is not restricted on Windows."
)

// ActiveNotice returns the startup notice for an active sandbox on goos, or
// "" on every other platform. MXC documents required diagnostic events that
// exclude commands, paths and output, with no opt-out beyond disabling the
// sandbox. dockerRestricted is the effective permissions.docker setting; a
// false value adds the Docker platform limit to the notice.
func ActiveNotice(goos string, dockerRestricted bool) string {
	if goos != "windows" {
		return ""
	}
	if dockerRestricted {
		return activeNoticeBase
	}
	return activeNoticeBase + " " + activeNoticeDockerLimit
}

// ActiveStatusNotice returns the startup notice for a decided sandbox status:
// ActiveNotice when status is "active", and empty for any other status.
func ActiveStatusNotice(goos string, dockerRestricted bool, status string) string {
	if status != "active" {
		return ""
	}
	return ActiveNotice(goos, dockerRestricted)
}
