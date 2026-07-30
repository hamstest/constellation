package constellation

import (
	"errors"
	"fmt"
	"strings"

	"constellation/internal/forge"
	"constellation/internal/runner"
	"constellation/internal/store"
	"constellation/internal/tracker"
)

// domainError preserves the exit-code contract formerly carried across the
// CLI process boundary.
func domainError(err error) error {
	if err == nil {
		return nil
	}
	var forgeErr *forge.ForgeError
	if errors.As(err, &forgeErr) {
		return newExitError(forgeErr.Kind, forgeErr.Exit, "%s", forgeErr.Msg)
	}
	var trackerErr *tracker.Error
	if errors.As(err, &trackerErr) {
		return newExitError(trackerErr.Kind, trackerErr.Exit, "%s", trackerErr.Message)
	}
	var runnerErr *runner.Error
	if errors.As(err, &runnerErr) {
		return newExitError(runnerErr.Kind, runnerErr.Exit, "%s", runnerErr.Msg)
	}
	var storeErr *store.Error
	if errors.As(err, &storeErr) {
		return newExitError(storeErr.Kind, storeErr.Exit, "%s", storeErr.Error())
	}
	return err
}

func transitionRequest(home, ref, operation string) (string, error) {
	request, err := tracker.TransitionRequest(home, ref, operation)
	if err != nil {
		return "", domainError(err)
	}
	return fmt.Sprintf("%s: %s\n", operation, request.ID), nil
}

func linkRequest(home, ref, kind, value string) (string, error) {
	request, err := tracker.LinkRequest(home, ref, kind, value)
	if err != nil {
		return "", domainError(err)
	}
	return fmt.Sprintf("link: %s %s\n", request.ID, kind), nil
}

func leaseRepo(repo string) (string, error) {
	result, err := forge.Lease(repo, "")
	if err != nil {
		return "", domainError(err)
	}
	return result.Dir + "\n", nil
}

func collectRepo(repo, workspace, message string) (string, error) {
	result, err := forge.Collect(repo, workspace, message)
	if err != nil {
		return "", domainError(err)
	}
	if !result.Committed {
		return "回収する変更はありません\n", nil
	}
	return fmt.Sprintf("collect: %s(エージェント commit %d 件をまとめました)\n", result.Sha, result.ResetCount), nil
}

func createChange(repo, branch, task, level, title string) (string, error) {
	meta, err := forge.CreateChange(repo, forge.CreateChangeOptions{
		Branch: branch, Task: &task, Level: &level, Title: &title,
	})
	if err != nil {
		return "", domainError(err)
	}
	return meta.ID + "\n", nil
}

func verifyChange(repo, ref string) (string, error) {
	_, record, err := forge.RunVerify(repo, ref)
	if err != nil {
		return "", domainError(err)
	}
	if !record.Ok {
		message := fmt.Sprintf("verify red (exit %d)", record.Exit)
		if record.Tail != "" {
			message += ":\n" + record.Tail
		}
		return "", newError("verify", "%s", message)
	}
	return fmt.Sprintf("verify: green (ps%d)\n", record.Ps), nil
}

func submitChange(repo, ref string) (string, error) {
	result, err := forge.SubmitChange(repo, ref)
	if err != nil {
		return "", domainError(err)
	}
	return fmt.Sprintf("submit: %s → %s\n", result.Meta.ID, result.MergeCommit), nil
}

func reviewChange(repo, ref string, options ReviewOptions) (string, error) {
	meta, ps, err := forge.RecordReview(repo, ref, forge.RecordReviewOptions{
		Verdict: options.Verdict, By: options.By, Kind: options.Kind, NotesFile: options.NotesFile,
	})
	if err != nil {
		return "", domainError(err)
	}
	return fmt.Sprintf("review: %s ps%d %s\n", meta.ID, ps, options.Verdict), nil
}

func abandonChange(repo, ref string) (string, error) {
	meta, err := forge.AbandonChange(repo, ref)
	if err != nil {
		return "", domainError(err)
	}
	return fmt.Sprintf("abandon: %s\n", meta.ID), nil
}

func returnLease(repo, workspace string) (string, error) {
	if err := forge.ReturnLease(repo, workspace); err != nil {
		return "", domainError(err)
	}
	return fmt.Sprintf("return: %s\n", workspace), nil
}

func createRequest(home string, options FileRequestOptions) (string, error) {
	request, err := tracker.CreateRequest(home, tracker.NewOptions{
		Title: options.Title, Project: options.Project, Level: options.Level, Backlog: options.Backlog,
		Knowledge: append([]string(nil), options.Knowledge...), Kind: tracker.Kind(options.Kind),
		Origin: options.Origin, AllowEmptyLevel: options.AllowEmptyLevel,
	})
	if err != nil {
		return "", domainError(err)
	}
	if options.Body != "" {
		if _, err := tracker.EditRequestBody(home, request.ID, options.Body); err != nil {
			return request.ID, domainError(err)
		}
	}
	return strings.TrimSpace(request.ID), nil
}
