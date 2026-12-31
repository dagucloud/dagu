// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"unicode/utf8"

	daguapi "github.com/dagucloud/dagu/v3/api/v1"
	frontendapi "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v3/internal/skill"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The skills of the Skills page, Spec 096, read and changed through the
// skills API, which checks the caller's role and records the audit.

func (svc *Service) listSkills(ctx context.Context) (map[string]any, error) {
	resp, err := svc.apiIn(ctx).ListSkills(ctx, daguapi.ListSkillsRequestObject{})
	if err != nil {
		return nil, err
	}
	list, ok := resp.(daguapi.ListSkills200JSONResponse)
	if !ok {
		return nil, fmt.Errorf("unexpected skill list response %T", resp)
	}
	return map[string]any{"items": list.Skills, "truncated": list.Truncated}, nil
}

func (svc *Service) getSkill(ctx context.Context, name string) (daguapi.SkillDetail, error) {
	resp, err := svc.apiIn(ctx).GetSkill(ctx, daguapi.GetSkillRequestObject{Name: name})
	if err != nil {
		return daguapi.SkillDetail{}, err
	}
	detail, ok := resp.(daguapi.GetSkill200JSONResponse)
	if !ok {
		return daguapi.SkillDetail{}, fmt.Errorf("unexpected skill response %T", resp)
	}
	return daguapi.SkillDetail(detail), nil
}

func normalizeSkill(detail daguapi.SkillDetail) map[string]any {
	return map[string]any{
		"name":        detail.Name,
		"description": detail.Summary.Description,
		"content":     detail.Content,
		"mimeType":    resourceMIMEText,
		"hash":        detail.Hash,
		"valid":       detail.Summary.Valid,
		"errors":      detail.Errors,
		"warnings":    detail.Warnings,
		"files":       detail.Files,
	}
}

// readSkillFile returns the text of one file of a skill. A file that is not
// UTF-8 text, such as an image of assets/, is refused.
func (svc *Service) readSkillFile(ctx context.Context, name, filePath string) (map[string]any, error) {
	data, hash, err := svc.apiIn(ctx).GetSkillFileData(ctx, name, filePath)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, invalidTargetValue(readTargetSkillFile, readFieldPath, "The skill file is not UTF-8 text; dagu_read returns text files only.")
	}
	return map[string]any{"name": name, "path": filePath, "content": string(data), "hash": hash}, nil
}

// changeUpsertSkill writes SKILL.md, which creates a missing skill, or
// another file of an existing skill. The write applies only while the skill
// has the version the change read.
func (svc *Service) changeUpsertSkill(ctx context.Context, input changeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	rel, noun := skill.FileName, "Skill"
	if canonicalChangeType(input.Type) == changeTypeUpsertSkillFile {
		rel, noun = input.Path, "Skill file"
	}
	current, err := svc.getSkill(ctx, input.Name)
	newSkill := isAPINotFound(err)
	if err != nil && (!newSkill || rel != skill.FileName) {
		return nil, nil, err
	}
	created := newSkill || !slices.ContainsFunc(current.Files, func(f daguapi.SkillFile) bool { return f.Path == rel })

	data := []byte(input.Content)
	issues := skill.CheckWrite(input.Name, rel, data)
	if !newSkill {
		issues = append(issues, skill.CheckQuota(skillFiles(current), rel, int64(len(data)))...)
	}
	output := skillChangeOutput(input)
	output["created"] = created
	output["updated"] = !created
	output["contentBytes"] = len(data)
	errs := issuesOf(issues, skill.SeverityError)
	output["errors"] = errs
	output["warnings"] = issuesOf(issues, skill.SeverityWarning)
	if len(errs) > 0 {
		output["valid"] = false
		return resultWithLinks(noun + " change is not valid; no changes were applied."), output, nil
	}
	if input.Mode == changeModePreview {
		return resultWithLinks(noun + " change is valid. Re-run with mode=apply to write it."), output, nil
	}

	result, err := svc.putSkillFile(ctx, input.Name, rel, data, current.Hash)
	if err != nil {
		return nil, nil, err
	}
	output["applied"] = true
	output["skill"] = skillState(result)
	text := withGitData(output, noun+" change applied.", svc.changeGitData(ctx, nil, skillSyncItem(input.Name, rel, false)))
	return resultWithLinks(text), output, nil
}

// putSkillFile writes data at rel of the skill name. hash is the version of
// the skill the change read, and is empty for a skill to create.
func (svc *Service) putSkillFile(ctx context.Context, name, rel string, data []byte, hash string) (daguapi.SkillWriteResult, error) {
	if rel != skill.FileName {
		resp, err := svc.apiIn(ctx).PutSkillFile(ctx, daguapi.PutSkillFileRequestObject{
			Name:   name,
			Params: daguapi.PutSkillFileParams{Path: rel, IfMatch: &hash},
			Body:   bytes.NewReader(data),
		})
		if err != nil {
			return daguapi.SkillWriteResult{}, err
		}
		switch result := resp.(type) {
		case daguapi.PutSkillFile200JSONResponse:
			return daguapi.SkillWriteResult(result), nil
		case daguapi.PutSkillFile400JSONResponse:
			return daguapi.SkillWriteResult{}, skillRefusal(http.StatusBadRequest, daguapi.SkillError(result))
		case daguapi.PutSkillFile409JSONResponse:
			return daguapi.SkillWriteResult{}, skillRefusal(http.StatusConflict, daguapi.SkillError(result))
		default:
			return daguapi.SkillWriteResult{}, fmt.Errorf("unexpected skill file write response %T", resp)
		}
	}

	params := daguapi.UpdateSkillParams{IfMatch: &hash}
	if hash == "" {
		params = daguapi.UpdateSkillParams{IfNoneMatch: new("*")}
	}
	resp, err := svc.apiIn(ctx).UpdateSkill(ctx, daguapi.UpdateSkillRequestObject{
		Name:   name,
		Params: params,
		Body:   &daguapi.UpdateSkillJSONRequestBody{Content: string(data)},
	})
	if err != nil {
		return daguapi.SkillWriteResult{}, err
	}
	switch result := resp.(type) {
	case daguapi.UpdateSkill200JSONResponse:
		return daguapi.SkillWriteResult(result), nil
	case daguapi.UpdateSkill400JSONResponse:
		return daguapi.SkillWriteResult{}, skillRefusal(http.StatusBadRequest, daguapi.SkillError(result))
	case daguapi.UpdateSkill409JSONResponse:
		return daguapi.SkillWriteResult{}, skillRefusal(http.StatusConflict, daguapi.SkillError(result))
	default:
		return daguapi.SkillWriteResult{}, fmt.Errorf("unexpected skill write response %T", resp)
	}
}

func (svc *Service) changeDeleteSkill(ctx context.Context, input changeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	current, err := svc.getSkill(ctx, input.Name)
	if err != nil {
		return nil, nil, err
	}
	output := skillChangeOutput(input)
	if input.Mode == changeModePreview {
		return resultWithLinks("Skill deletion is valid. Re-run with mode=apply to delete it."), output, nil
	}
	missing := svc.missingSyncItems(ctx, skillSyncItem(input.Name, "", true))
	resp, err := svc.apiIn(ctx).DeleteSkill(ctx, daguapi.DeleteSkillRequestObject{
		Name:   input.Name,
		Params: daguapi.DeleteSkillParams{IfMatch: &current.Hash},
	})
	if err != nil {
		return nil, nil, err
	}
	switch result := resp.(type) {
	case daguapi.DeleteSkill204Response:
	case daguapi.DeleteSkill409JSONResponse:
		return nil, nil, skillRefusal(http.StatusConflict, daguapi.SkillError(result))
	default:
		return nil, nil, fmt.Errorf("unexpected skill delete response %T", resp)
	}
	output["applied"] = true
	text := withGitData(output, "Skill deletion applied.", svc.changeGitData(ctx, missing, skillSyncItem(input.Name, "", true)))
	return resultWithLinks(text), output, nil
}

func (svc *Service) changeDeleteSkillFile(ctx context.Context, input changeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	current, err := svc.getSkill(ctx, input.Name)
	if err != nil {
		return nil, nil, err
	}
	if err := svc.apiIn(ctx).CheckSkillFileDelete(ctx, input.Name, input.Path); err != nil {
		if isAPINotFound(err) {
			return nil, nil, &frontendapi.Error{Code: daguapi.ErrorCodeNotFound, Message: "Skill file not found", HTTPStatus: http.StatusNotFound}
		}
		return nil, nil, err
	}
	output := skillChangeOutput(input)
	if input.Mode == changeModePreview {
		return resultWithLinks("Skill file deletion is valid. Re-run with mode=apply to delete it."), output, nil
	}
	resp, err := svc.apiIn(ctx).DeleteSkillFile(ctx, daguapi.DeleteSkillFileRequestObject{
		Name:   input.Name,
		Params: daguapi.DeleteSkillFileParams{Path: input.Path, IfMatch: &current.Hash},
	})
	if err != nil {
		return nil, nil, err
	}
	var result daguapi.SkillWriteResult
	switch body := resp.(type) {
	case daguapi.DeleteSkillFile200JSONResponse:
		result = daguapi.SkillWriteResult(body)
	case daguapi.DeleteSkillFile400JSONResponse:
		return nil, nil, skillRefusal(http.StatusBadRequest, daguapi.SkillError(body))
	case daguapi.DeleteSkillFile409JSONResponse:
		return nil, nil, skillRefusal(http.StatusConflict, daguapi.SkillError(body))
	default:
		return nil, nil, fmt.Errorf("unexpected skill file delete response %T", resp)
	}
	output["applied"] = true
	output["skill"] = skillState(result)
	text := withGitData(output, "Skill file deletion applied.", svc.changeGitData(ctx, nil, skillSyncItem(input.Name, input.Path, false)))
	return resultWithLinks(text), output, nil
}

func skillChangeOutput(input changeInput) map[string]any {
	output := map[string]any{
		"mode":       input.Mode,
		"type":       input.Type,
		"skillName":  input.Name,
		"valid":      true,
		"applied":    false,
		"references": defaultReferenceURIs(),
	}
	if input.Path != "" {
		output["path"] = input.Path
	}
	if input.Namespace != "" {
		output[fieldNamespace] = input.Namespace
	}
	return output
}

// skillState describes a skill after a write: its new version, and whether
// a step can load it.
func skillState(result daguapi.SkillWriteResult) map[string]any {
	return map[string]any{
		"hash":     result.Hash,
		"valid":    len(result.Errors) == 0,
		"errors":   result.Errors,
		"warnings": result.Warnings,
	}
}

// skillFiles returns the files of a skill as the skill checks take them.
func skillFiles(detail daguapi.SkillDetail) []skill.File {
	files := make([]skill.File, 0, len(detail.Files))
	for _, f := range detail.Files {
		files = append(files, skill.File{Path: f.Path, Size: f.Size})
	}
	return files
}

func issuesOf(issues []skill.Issue, severity string) []skill.Issue {
	out := []skill.Issue{}
	for _, issue := range issues {
		if issue.Severity == severity {
			out = append(out, issue)
		}
	}
	return out
}

// skillRefusal is the error of a skill write that the skills API refused
// with a typed body.
func skillRefusal(status int, body daguapi.SkillError) error {
	return &frontendapi.Error{Code: body.Code, Message: body.Message, HTTPStatus: status}
}

// isAPINotFound reports whether the API answered err for a thing that does
// not exist.
func isAPINotFound(err error) bool {
	apiErr, ok := errors.AsType[*frontendapi.Error](err)
	return ok && apiErr.HTTPStatus == http.StatusNotFound
}

// isSkillChangeType reports whether a change type changes a skill.
func isSkillChangeType(changeType string) bool {
	switch changeType {
	case changeTypeUpsertSkill, changeTypeDeleteSkill, changeTypeUpsertSkillFile, changeTypeDeleteSkillFile:
		return true
	default:
		return false
	}
}

// isSkillReadTarget reports whether a read target reads skills.
func isSkillReadTarget(target string) bool {
	return target == readTargetSkills || target == readTargetSkill || target == readTargetSkillFile
}
