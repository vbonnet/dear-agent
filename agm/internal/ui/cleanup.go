package ui

import (
	"time"

	"github.com/charmbracelet/huh"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

// CleanupMultiSelect shows multi-select UI for batch cleanup
func CleanupMultiSelect(sessions []*Session, cfg *Config) (*CleanupResult, error) {
	// Group sessions by status and age
	stopped := filterByAge(filterStopped(sessions), cfg.Defaults.CleanupThresholdDays)
	archived := filterByAge(filterArchived(sessions), cfg.Defaults.ArchiveThresholdDays)

	byID := make(map[string]*Session)
	stoppedOpts := cleanupOptions(stopped, byID)
	archivedOpts := cleanupOptions(archived, byID)

	// Multi-select form
	var toArchive, toDelete []string

	groups := []*huh.Group{}

	// Add stopped sessions group if any
	if len(stoppedOpts) > 0 {
		groups = append(groups, huh.NewGroup(
			huh.NewNote().
				Title("Stopped Sessions (>30 days)").
				Description("Suggested for archival"),
			huh.NewMultiSelect[string]().
				Title("Select sessions to archive:").
				Options(stoppedOpts...).
				Value(&toArchive).
				Limit(20),
		))
	}

	// Add archived sessions group if any
	if len(archivedOpts) > 0 {
		groups = append(groups, huh.NewGroup(
			huh.NewNote().
				Title("Archived Sessions (>90 days)").
				Description("Suggested for deletion"),
			huh.NewMultiSelect[string]().
				Title("Select sessions to delete:").
				Options(archivedOpts...).
				Value(&toDelete).
				Limit(20),
		))
	}

	if len(groups) == 0 {
		return &CleanupResult{}, nil
	}

	form := huh.NewForm(groups...).WithTheme(getTheme(cfg.UI.Theme))

	if err := form.Run(); err != nil {
		return nil, err
	}

	return &CleanupResult{
		ToArchive: pickedSessions(toArchive, byID),
		ToDelete:  pickedSessions(toDelete, byID),
	}, nil
}

// cleanupOptions offers each session by its ID, because names can repeat.
func cleanupOptions(sessions []*Session, byID map[string]*Session) []huh.Option[string] {
	options := make([]huh.Option[string], len(sessions))
	for i, s := range sessions {
		options[i] = huh.NewOption(formatCleanupOption(s), s.SessionID)
		byID[s.SessionID] = s
	}
	return options
}

func pickedSessions(ids []string, byID map[string]*Session) []*Session {
	picked := make([]*Session, 0, len(ids))
	for _, id := range ids {
		if s, ok := byID[id]; ok {
			picked = append(picked, s)
		}
	}
	return picked
}

func filterStopped(sessions []*Session) []*Session {
	var result []*Session
	for _, s := range sessions {
		if s.Status == "stopped" {
			result = append(result, s)
		}
	}
	return result
}

func filterArchived(sessions []*Session) []*Session {
	var result []*Session
	for _, s := range sessions {
		if s.Lifecycle == manifest.LifecycleArchived {
			result = append(result, s)
		}
	}
	return result
}

func filterByAge(sessions []*Session, days int) []*Session {
	if days <= 0 {
		return sessions
	}

	cutoff := time.Now().AddDate(0, 0, -days)
	var result []*Session

	for _, s := range sessions {
		if s.UpdatedAt.Before(cutoff) {
			result = append(result, s)
		}
	}

	return result
}

func formatCleanupOption(s *Session) string {
	age := formatRelativeTime(s.UpdatedAt)
	project := s.Context.Project
	if len(project) > 30 {
		project = "..." + project[len(project)-27:]
	}
	return s.Name + " (" + age + ") - " + project
}
