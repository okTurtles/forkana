// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"

	repo_model "code.gitea.io/gitea/models/repo"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/log"
	"code.gitea.io/gitea/modules/repository"
	notify_service "code.gitea.io/gitea/services/notify"
)

// Init registers the notifier that tells moderation about changes to articles.
func Init() error {
	notify_service.RegisterNotifier(&moderationNotifier{})
	return nil
}

type moderationNotifier struct {
	notify_service.NullNotifier
}

var _ notify_service.Notifier = &moderationNotifier{}

// PushCommits runs when commits reach an article by the web editor, a git push or a merged change
// request. A commit that skips the push hooks, as a change request's Edit page makes, isn't seen. A failure is only logged: a push never fails because of moderation.
func (*moderationNotifier) PushCommits(ctx context.Context, pusher *user_model.User, repo *repo_model.Repository, opts *repository.PushUpdateOptions, _ *repository.PushCommits) {
	if err := articlePushed(ctx, pusher, repo, opts); err != nil {
		log.Error("moderation: push to %s: %v", repo.FullName(), err)
	}
}
