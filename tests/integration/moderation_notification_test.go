// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"maps"
	"net/http"
	"testing"

	activities_model "code.gitea.io/gitea/models/activities"
	auth_model "code.gitea.io/gitea/models/auth"
	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/test"
	moderation_service "code.gitea.io/gitea/services/moderation"
	"code.gitea.io/gitea/tests"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestModerationNotifications follows two decisions into Notifications, as the page and the API
// show them to the owner and the reporter, and checks that neither says who reported or decided,
// nor names the private cases repository.
func TestModerationNotifications(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.Moderation.Enabled, true)()

	ctx := t.Context()
	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1}) // decides
	reporter := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	other := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	article := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	require.NoError(t, article.LoadOwner(ctx))
	require.NoError(t, article.LoadSubject(ctx))
	owner := article.Owner
	_, err := moderation_service.EnsureSetup(ctx, moderation_service.SetupOptions{Owner: admin})
	require.NoError(t, err)

	adminSession, ownerSession := loginUser(t, admin.Name), loginUser(t, owner.Name)
	reporterSession, otherSession := loginUser(t, reporter.Name), loginUser(t, other.Name)

	report := func(t *testing.T, reason string) *issues_model.Issue {
		t.Helper()
		req := NewRequestWithJSON(t, "POST", fmt.Sprintf("/subject/%s/%s/-/report", article.SubjectRelation.Slug, owner.Name), reportBody{
			ClientToken: uuid.NewString(), Anchor: "whole", Reasons: []reportReason{{reason, "Secret explanation."}},
		})
		req.SetHeader("X-Csrf-Token", GetUserCSRFToken(t, reporterSession))
		reporterSession.MakeRequest(t, req, http.StatusOK)
		c, err := moderation_model.FindOpenCase(ctx, article.ID, moderation_model.SectionWholeArticle, moderation_model.Reason(reason))
		require.NoError(t, err)
		require.NotNil(t, c)
		issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: c.IssueID})
		adminSession.MakeRequest(t, NewRequestWithValues(t, "POST", fmt.Sprintf("/-/moderation/cases/%d/assign", issue.Index),
			map[string]string{"_csrf": GetUserCSRFToken(t, adminSession)}), http.StatusOK)
		return issue
	}
	decide := func(t *testing.T, issue *issues_model.Issue, fields map[string]string) {
		t.Helper()
		values := map[string]string{"_csrf": GetUserCSRFToken(t, adminSession)}
		maps.Copy(values, fields)
		adminSession.MakeRequest(t, NewRequestWithValues(t, "POST", fmt.Sprintf("/-/moderation/cases/%d/decide", issue.Index), values), http.StatusOK)
	}
	// text is the moderation rows of the user's page, checked for what they must not say
	text := func(t *testing.T, s *TestSession, issue *issues_model.Issue, secrets ...string) string {
		t.Helper()
		doc := NewHTMLParser(t, s.MakeRequest(t, NewRequest(t, "GET", "/notifications?source=moderation"), http.StatusOK).Body)
		list := doc.Find("#notification_table")
		require.Positive(t, list.Find(`a[href$="/open"]`).Length())
		html, err := list.Html()
		require.NoError(t, err)
		for _, secret := range append(secrets, admin.Name, setting.Moderation.Repo, issue.Title, "Secret explanation.", "notification.moderation") {
			assert.NotContains(t, html, secret)
		}
		return list.Text()
	}
	row := func(t *testing.T, source activities_model.NotificationSource, userID int64) *activities_model.Notification {
		t.Helper()
		return unittest.AssertExistsAndLoadBean(t, &activities_model.Notification{Source: source, UserID: userID}, unittest.OrderBy("id DESC"))
	}
	const alert, outcome = activities_model.NotificationSourceModeration, activities_model.NotificationSourceModerationOutcome

	issue := report(t, "no-source")
	decide(t, issue, map[string]string{"decision": "sources-requested", "owner_note": "Please <b>add</b> one."})

	t.Run("SourcesRequested", func(t *testing.T) {
		got := text(t, ownerSession, issue, reporter.Name)
		assert.Contains(t, got, "needs a source")
		assert.Contains(t, got, "Please <b>add</b> one.", "the note is plain text")
		got = text(t, reporterSession, issue)
		assert.Contains(t, got, "sources were requested")
		assert.NotContains(t, got, "Please", "the note to the owner")
	})

	t.Run("API", func(t *testing.T) {
		for _, u := range []*user_model.User{owner, reporter} {
			token := getUserToken(t, u.Name, auth_model.AccessTokenScopeReadNotification)
			body := MakeRequest(t, NewRequest(t, "GET", "/api/v1/notifications?subject-type=repository").AddTokenAuth(token), http.StatusOK).Body.String()
			assert.Contains(t, body, article.FullName())
			assert.NotContains(t, body, setting.Moderation.Repo)
			assert.NotContains(t, body, issue.Title)
		}
	})

	t.Run("Open", func(t *testing.T) {
		n := row(t, alert, owner.ID)
		status := func() activities_model.NotificationStatus {
			return unittest.AssertExistsAndLoadBean(t, &activities_model.Notification{ID: n.ID}).Status
		}
		ownerSession.MakeRequest(t, NewRequest(t, "GET", article.Link()), http.StatusOK)
		assert.Equal(t, activities_model.NotificationStatusUnread, status(), "visiting the article doesn't mark it read")
		link := fmt.Sprintf("/notifications/%d/open", n.ID)
		otherSession.MakeRequest(t, NewRequest(t, "GET", link), http.StatusNotFound)
		assert.Equal(t, activities_model.NotificationStatusUnread, status())
		resp := ownerSession.MakeRequest(t, NewRequest(t, "GET", link), http.StatusSeeOther)
		assert.Equal(t, article.Link(), test.RedirectURL(resp))
		assert.Equal(t, activities_model.NotificationStatusRead, status())
		MakeRequest(t, NewRequest(t, "GET", link), http.StatusSeeOther) // to the sign-in page
	})

	decide(t, issue, map[string]string{"decision": "resolved", "owner_note": "Thanks."})
	t.Run("Resolved", func(t *testing.T) {
		got := text(t, reporterSession, issue)
		assert.Contains(t, got, "was upheld")
		assert.Contains(t, got, "the owner fixed it")
	})

	t.Run("RemovedWithWarning", func(t *testing.T) {
		issue := report(t, "off-topic-or-spam")
		decide(t, issue, map[string]string{"decision": "removed", "remove_scope": "article", "owner_action": "warn", "owner_note": "It is spam.", "reporter_note": "We removed it."})
		got := text(t, ownerSession, issue, reporter.Name, "We removed it.")
		assert.Contains(t, got, "sent you a warning")
		assert.Contains(t, got, "It is spam.")
		got = text(t, reporterSession, issue)
		assert.Contains(t, got, "the article was removed")
		assert.Contains(t, got, "We removed it.")
		assert.NotContains(t, got, "warning")
		assert.NotContains(t, got, "It is spam.")
		assert.Equal(t, 2, unittest.GetCount(t, &activities_model.Notification{Source: outcome, UserID: reporter.ID}), "two sends, two rows")

		// the row of a later decision that removes only a section
		comment := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ID: row(t, alert, owner.ID).CommentID})
		meta := comment.CommentMetaData.ModerationDecision
		meta.Scope, meta.ReversedScope = moderation_model.RemoveSection, moderation_model.RemoveArticle
		_, err := db.GetEngine(ctx).ID(comment.ID).Cols("comment_meta_data").Update(comment)
		require.NoError(t, err)
		assert.Contains(t, text(t, ownerSession, issue, reporter.Name), "The article is back")

		// and of one that reverses a section's removal
		meta.Decision, meta.Scope, meta.OwnerAction, meta.ReversedScope = moderation_model.DecisionDismissed, "", "", moderation_model.RemoveSection
		_, err = db.GetEngine(ctx).ID(comment.ID).Cols("comment_meta_data").Update(comment)
		require.NoError(t, err)
		assert.Contains(t, text(t, ownerSession, issue, reporter.Name), "You can restore the section")
	})
}
