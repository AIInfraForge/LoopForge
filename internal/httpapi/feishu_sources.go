package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	"agentflow/internal/credcrypt"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/feishu"
	"agentflow/internal/runtime"
)

var errFSCode = errors.New("无法安全读取所选代码。请确认文件在当前项目和执行机器的工作区内，最多 5 个文本文件，共 128 KiB。")

func feishuCodePath(name string) bool {
	if !fs.ValidPath(name) || len(name) > 512 || strings.ContainsAny(name, `\:%`) || strings.IndexFunc(name, unicode.IsControl) >= 0 || workspacePathSensitive(name) {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part != strings.TrimSpace(part) || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".") {
			return false
		}
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".go", ".js", ".jsx", ".ts", ".tsx", ".py", ".java", ".kt", ".rs", ".swift", ".cs", ".c", ".cpp", ".h", ".hpp", ".css", ".scss", ".vue", ".html", ".md", ".rb", ".php", ".sql", ".proto", ".dart", ".scala", ".lua", ".svelte":
		return true
	}
	return false
}

// A workspace is optional. When code is requested, bind only to the
// server's stored checkout and generation. Never accept a machine, a host
// path or a credential from the analysis request.
type analysisWorkspaceRef struct {
	RunID, Status, Layout string
	RunnerID              string
	RunnerOwner           int64
	Generation            int
	LocalRoot             string
}

func (h *feishuHandlers) analysisWorkspace(owner int64, in feishuAnalysis) (analysisWorkspaceRef, error) {
	var empty analysisWorkspaceRef
	if len(in.Paths) == 0 && in.WorkspaceRunID == "" {
		return empty, nil
	}
	if h.engine == nil || h.runs == nil || len(in.Paths) == 0 || len(in.Paths) > 5 || in.WorkspaceRunID == "" || len(in.WorkspaceRunID) > 256 || owner <= 0 {
		return empty, errFSCode
	}
	seen := map[string]bool{}
	for _, p := range in.Paths {
		if !feishuCodePath(p) || seen[p] {
			return empty, errFSCode
		}
		seen[p] = true
	}
	// analysisIdentity has already checked read access to this project.
	// Disallow personal workspaces and child runs aliasing other checkouts.
	run, ok := h.repo.RunState(in.WorkspaceRunID)
	if !ok || run.ID != in.WorkspaceRunID || run.ExecutionContext.ProjectID != in.ProjectID || run.IsPersonalWorkspace() ||
		run.CancelRequested || !run.WorkspaceCleanedAt.IsZero() || engine.WorkspaceRunID(run) != run.ID {
		return empty, errFSCode
	}
	ref := analysisWorkspaceRef{
		RunID: run.ID, Generation: run.Generation, Status: run.Status,
		Layout: run.ExecutionContext.RunnerWorkspaceLayout, RunnerID: h.engine.RunExecutionRunner(run),
	}
	if ref.RunnerID != "" {
		runner, ok := h.repo.Runner(ref.RunnerID)
		if !ok || runner.ID != ref.RunnerID || (runner.OwnerUserID != owner && !runner.SharedWithProject(in.ProjectID)) {
			return empty, errFSCode
		}
		ref.RunnerOwner = runner.OwnerUserID
	} else {
		if run.ExecutionContext.ExecutionMode == domain.ExecutionModeRunner {
			return empty, errFSCode
		}
		root, reason := h.engine.LocalRunWorkspace(run)
		if reason != "" || root == "" {
			return empty, errFSCode
		}
		ref.LocalRoot = root
	}
	return ref, nil
}

func (h *feishuHandlers) analysisCode(ctx context.Context, ref analysisWorkspaceRef, paths []string, current func() bool) (map[string]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	release, err := h.runs.workspaceFiles.Acquire(ctx, ref.RunID)
	if err != nil {
		return nil, errFSCode
	}
	defer release()
	code := make(map[string]string, len(paths))
	budget := 128 << 10
	for _, name := range paths {
		if !current() {
			return nil, errFSChanged
		}
		var content string
		if ref.RunnerID == "" {
			content, _, err = readWorkspaceFile(ref.LocalRoot, name)
			if err != nil {
				return nil, errFSCode
			}
		} else {
			// The standard workspace RPC carries only the file selector.
			// No Feishu URL, question, document or model data goes to a Runner.
			reply, status, _ := h.runs.requestRunnerWorkspace(ctx, ref.RunnerID, domain.RunnerWorkspaceRequest{
				Operation: domain.RunnerWorkspaceOperationFile, RunID: ref.RunID,
				WorkspaceLayout: ref.Layout, RunStatus: ref.Status, Path: name,
			})
			var data struct {
				Path, Content, SHA256, Ref string
				Size                       int64
			}
			if status != 0 || reply.Status != http.StatusOK || reply.Error != "" || len(reply.Payload) > 1<<20 ||
				json.Unmarshal(reply.Payload, &data) != nil || data.Path != name || data.Ref != "" ||
				int64(len(data.Content)) != data.Size || runtime.WorkspaceContentSHA(data.Content) != data.SHA256 {
				return nil, errFSCode
			}
			content = data.Content
		}
		budget -= len(content)
		if budget < 0 || !utf8.ValidString(content) || strings.ContainsRune(content, 0) || strings.Contains(content, "PRIVATE KEY-----") {
			return nil, errFSCode
		}
		code[name] = content
	}
	return code, nil
}

func (h *feishuHandlers) appToken(ctx context.Context, app domain.FeishuApp) (string, error) {
	keys, err := credcrypt.FromEnv()
	if err != nil || keys == nil || !credcrypt.IsSealed(app.SealedSecret) {
		return "", errFSCredentials
	}
	cleartext, err := keys.Open(app.SealedSecret, feishuSecretAAD(app.OwnerUserID, app.AppID, app.SecretVersion))
	if err != nil || len(cleartext) == 0 {
		return "", errFSCredentials
	}
	defer clear(cleartext)
	token, err := h.client.Authenticate(ctx, app.AppID, string(cleartext))
	if err != nil || token == "" {
		return "", errFSCredentials
	}
	return token, nil
}

// Include media identity even though Feishu deliberately omits its token from
// JSON. The digest is kept inside the encrypted loop result or this request.
func analysisDigest(doc feishu.Result) string {
	parts := []any{doc}
	for _, item := range doc.Items {
		parts = append(parts, mediaFingerprint(item))
	}
	raw, _ := json.Marshal(parts)
	return feishuHash(string(raw))
}

func (h *feishuHandlers) resource(ctx context.Context, app domain.FeishuApp, url string, live func() bool) (feishu.Result, string, error) {
	for attempt := 0; attempt < 2; attempt++ {
		if !live() {
			return feishu.Result{}, "", errFSChanged
		}
		token, err := h.appToken(ctx, app)
		if err != nil {
			return feishu.Result{}, "", err
		}
		if !live() {
			return feishu.Result{}, "", errFSChanged
		}
		doc, err := h.client.Read(ctx, token, url)
		if attempt == 0 && feishu.IsTokenExpired(err) {
			continue
		}
		if err != nil {
			return feishu.Result{}, "", errors.New(feishu.PublicError(err))
		}
		return doc, token, nil
	}
	return feishu.Result{}, "", errFSSource
}

// Every delivery, including a future reopening of a scheduled result, is
// conditional on live access to the same version of the document.
func (h *feishuHandlers) verifyResource(ctx context.Context, owner int64, in feishuAnalysis, expected ...string) error {
	id, err := h.analysisIdentity(owner, in)
	if err != nil {
		return err
	}
	current := func() bool {
		if ctx.Err() != nil {
			return false
		}
		scope, e := h.analysisScope(owner, in)
		return e == nil && scope == id.scope
	}
	doc, _, err := h.resource(ctx, id.app, in.URL, current)
	if err != nil {
		return err
	}
	if len(expected) > 0 && (len(expected) != 1 || expected[0] != analysisDigest(doc)) {
		return errFSSource
	}
	if !current() {
		return errFSChanged
	}
	return nil
}

func (m *feishuModelInput) clearFiles() {
	for _, item := range m.Files {
		clear(item.Data)
	}
}

func (h *feishuHandlers) analysisMaterial(ctx context.Context, app domain.FeishuApp, in feishuAnalysis, current func() bool) (feishuModelInput, string, []string, error) {
	var empty feishuModelInput
	doc, token, err := h.resource(ctx, app, in.URL, current)
	if err != nil {
		return empty, "", nil, err
	}
	digest := analysisDigest(doc)
	material := feishuModelInput{Title: doc.Title, Text: doc.Text, Question: in.Question}
	warnings := []string{}
	if doc.Partial {
		warnings = append(warnings, "飞书仅返回了部分内容，分析限于已读取的部分。")
	}
	if !in.IncludeMedia {
		return material, digest, warnings, nil
	}
	budget, images, attempts := feishuAnalysisTotalLimit, 0, 0
	for _, it := range doc.Items {
		if mediaFingerprint(it) == "" {
			continue
		}
		if attempts >= feishuAnalysisFiles || budget == 0 {
			warnings = append(warnings, "素材达到本次分析上限，已跳过剩余素材。")
			break
		}
		if it.Kind == "image" && images >= feishuAnalysisImages {
			warnings = append(warnings, "已跳过超过图片数量上限的素材。")
			continue
		}
		if !current() {
			material.clearFiles()
			return empty, "", nil, errFSChanged
		}
		attempts++
		data, _, err := h.client.Download(ctx, token, it.Token)
		if err != nil || len(data) == 0 || len(data) > feishuAnalysisFileLimit || len(data) > budget {
			clear(data)
			warnings = append(warnings, "有素材不可下载或超出大小限制，未加入分析。")
			continue
		}
		if it.Kind == "image" {
			images++
		}
		budget -= len(data)
		material.Files = append(material.Files, feishuModelFile{Kind: it.Kind, Name: it.Name, Data: data})
	}
	if attempts > 0 {
		// Never deliver a removed embed, even if it disappeared during download.
		latest, _, err := h.resource(ctx, app, in.URL, current)
		if err != nil || analysisDigest(latest) != digest {
			material.clearFiles()
			return empty, "", nil, errFSSource
		}
	}
	return material, digest, warnings, nil
}
