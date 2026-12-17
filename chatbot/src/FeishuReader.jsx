import React, { useLayoutEffect, useRef, useState } from "react";
import { api } from "./api";
import { openCredentialSettings } from "./credentials";
import { uiText as t } from "./display-copy";
import { feishuDocumentURL } from "./feishu-link";
import { feishuPaths, feishuQuestion } from "./feishu-analysis";
import HarnessSelect from "./HarnessSelect";
import HarnessIcon from "./HarnessIcon";
import { IconButton } from "./ui";
import "./feishu-reader.css";

const endpoint = "/api/me/feishu-app";
const privateRequest = { cache: "no-store", redirect: "error" };
const imageTypes = new Set(["image/png", "image/jpeg", "image/webp", "image/gif"]);

function sameOwner(binding, user) {
  return !!user?.id && !user.isGuest && binding?.ownerUserId === user.id;
}

function stale(err) {
  return err.status === 401 || err.status === 409 || err.code === "feishu_account_changed";
}

// Render inert text only. Markdown/HTML viewers can load arbitrary resources
// referenced in a document, bypassing the authenticated media endpoint.
function DocumentText({ text }) {
  const parts = [];
  let rows = [];
  function flushTable() {
    if (!rows.length) return;
    parts.push(<div key={parts.length} className="feishu-table">
      <table><tbody>{rows.map((row, i) => (
        <tr key={i}>{row.map((value, j) => <td key={j}>{value}</td>)}</tr>
      ))}</tbody></table>
    </div>);
    rows = [];
  }
  let lines = [];
  for (const line of text.split("\n")) {
    const trimmed = line.trim();
    if (trimmed.startsWith("| ") && trimmed.endsWith(" |")) {
      if (lines.length) parts.push(lines.join("\n"));
      lines = [];
      rows.push(trimmed.slice(2, -2).split(" | "));
    } else {
      flushTable();
      lines.push(line);
    }
  }
  flushTable();
  return <div className="feishu-text" data-i18n-skip="">{parts}{lines.join("\n")}</div>;
}

function DocumentItem({ item, index, url, version, ownerUserId, onClose }) {
  const [loading, setLoading] = useState(false);
  const [preview, setPreview] = useState("");
  const [error, setError] = useState("");
  const request = useRef(null);
  const image = item.kind === "image";
  const media = image || item.kind === "attachment";
  const available = item.status === "available";
  const name = item.name || (image ? t("图片", "Image") : t("附件", "Attachment"));
  useLayoutEffect(() => () => {
    request.current?.abort();
    if (preview) URL.revokeObjectURL(preview);
  }, [preview]);

  async function fetchMedia() {
    if (request.current) return;
    const controller = new AbortController();
    request.current = controller;
    setLoading(true);
    setError("");
    try {
      const blob = await api(endpoint + "/media", {
        ...privateRequest, signal: controller.signal, method: "POST",
        body: JSON.stringify({ url, version, index, mediaRef: item.mediaRef, ownerUserId }),
      }, "blob");
      if (controller.signal.aborted) return;
      if (image) {
        if (!imageTypes.has(blob.type)) throw new Error(t("此图片格式不支持预览。", "Unsupported image format."));
        setPreview(URL.createObjectURL(blob));
      } else {
        const link = document.createElement("a");
        link.download = name;
        link.href = URL.createObjectURL(blob);
        try { link.click(); } finally { URL.revokeObjectURL(link.href); }
      }
    } catch (err) {
      if (!controller.signal.aborted) {
        if (stale(err)) onClose();
        else setError(err.message);
      }
    } finally {
      request.current = null;
      if (!controller.signal.aborted) setLoading(false);
    }
  }

  const action = image ? t("查看图片", "Preview") : t("下载附件", "Download");
  return (
    <li>
      <div className="feishu-item">
        {media && <HarnessIcon name={image ? "image" : "paperclip"} size={15} />}
        <span data-i18n-skip="">{name}</span>
        <small className={available ? "" : "feishu-warning"}>
          {available ? (media ? t("可读取", "Available") : t("已读取", "Read"))
            : item.status === "denied" ? t("无权限", "Access denied") : t("未读取", "Unavailable")}
        </small>
        {available && media && item.mediaRef && (
          <button type="button" className="feishu-action" disabled={loading}
            onClick={preview ? () => setPreview("") : fetchMedia}>
            {loading ? t("读取中…", "Loading…") : preview ? t("收起图片", "Hide image") : action}
          </button>
        )}
      </div>
      {item.detail && !preview && <small data-i18n-skip="">{item.detail}</small>}
      {preview && <img src={preview} alt={name} draggable="false" onError={() => {
        setPreview("");
        setError(t("无法显示这张图片。", "Could not display this image."));
      }} />}
      {error && <div role="alert">{error}</div>}
    </li>
  );
}

// Kept outside the ordinary draft, session, history and message queue. Closing
// it unmounts all media previews and aborts the requests belonging to this view.
export default function FeishuReader({ initialText, caret, user, projectName, context, onClose }) {
  const [text, setText] = useState(initialText);
  const [app, setApp] = useState(null);
  const [result, setResult] = useState(null);
  const [pending, setPending] = useState("");
  const [modelChoice, setModelChoice] = useState(null);
  const [includeMedia, setIncludeMedia] = useState(false);
  const [files, setFiles] = useState(null);
  const [submittedWorkspace, setSubmittedWorkspace] = useState("");
  const [error, setError] = useState("");
  const [expanded, setExpanded] = useState(false);
  const input = useRef(null);
  const output = useRef(null);
  const operation = useRef(null);
  const status = useRef(null);
  const url = feishuDocumentURL(text);
  const enabled = app?.configured && app.enabled;
  const question = feishuQuestion(text, url);
  const model = modelChoice ?? context.current;
  const modelValid = !!model && context.options.some((entry) => entry.value === model);
  const { paths, error: pathError } = feishuPaths(files || "");
  const canAnalyze = enabled && url && !pending && !context.unavailable && modelValid && question &&
    !pathError && (!paths.length || context.workspaceRunId);
  const answered = result?.answer !== undefined;
  useLayoutEffect(() => {
    // Never carry selected files into a replacement workspace.
    setFiles(null);
  }, [context.workspaceRunId]);
  useLayoutEffect(() => {
    const switchedFiles = submittedWorkspace && submittedWorkspace !== context.workspaceRunId;
    if ((answered || pending === "analyze") && (context.unavailable || !modelValid || switchedFiles)) {
      onClose();
    } else if (!modelValid && modelChoice) {
      setModelChoice(null);
    }
  }, [context.unavailable, context.workspaceRunId, submittedWorkspace, modelValid, modelChoice, answered, pending, onClose]);

  useLayoutEffect(() => {
    if (result) output.current?.focus({ preventScroll: true });
  }, [result]);

  useLayoutEffect(() => {
    input.current.focus({ preventScroll: true });
    input.current.setSelectionRange(caret, caret);
    const controller = new AbortController();
    const { signal } = controller;
    const changed = (event) => {
      if (event.source === window.parent && event.origin === location.origin &&
          event.data?.type === "agentflow-feishu-app-changed") onClose();
    };
    const storage = (event) => {
      if (!event.key || event.key === "agentflow.feishu-app-changed") onClose();
    };
    window.addEventListener("message", changed);
    window.addEventListener("storage", storage);
    window.addEventListener("pagehide", onClose);
    status.current = api(endpoint, { ...privateRequest, signal }).then((value) => {
      if (signal.aborted) return;
      if (!sameOwner(value, user)) return onClose();
      setApp(value);
      return value;
    }).catch((err) => {
      if (!signal.aborted) setError(err.message);
    });
    return () => {
      controller.abort();
      operation.current?.abort();
      window.removeEventListener("message", changed);
      window.removeEventListener("storage", storage);
      window.removeEventListener("pagehide", onClose);
    };
  }, [onClose, user?.id, user?.isGuest]);

  function cancel(reason) {
    operation.current?.abort();
    operation.current = null;
    setPending("");
    setError(reason);
  }

  function ask(summary = false) {
    const prompt = summary ? t("请总结这份文档的要点。", "Summarize the key points of this document.") : answered ? "" : question;
    setText(url + "\n" + prompt);
    setResult(null);
    setError("");
    requestAnimationFrame(() => {
      const editor = input.current;
      editor?.focus();
      editor?.setSelectionRange(editor.value.length, editor.value.length);
    });
  }

  async function submit(mode) {
    const analyze = mode === "analyze";
    if (!url || operation.current || (app && !enabled) || (!app && error) || (analyze && !canAnalyze)) return;
    const controller = new AbortController();
    const { signal } = controller;
    operation.current = controller;
    const timer = setTimeout(() => cancel(t("请求超时，请重试。", "Request timed out. Try again.")), 125000);
    signal.addEventListener("abort", () => clearTimeout(timer), { once: true });
    setPending(mode);
    setError("");
    // Pin this personal model independently of the chat composer. Media and
    // file consent applies to this analysis only, even on failure.
    if (analyze) {
      setModelChoice(model);
      setSubmittedWorkspace(paths.length ? context.workspaceRunId : "");
      setFiles(null);
      setIncludeMedia(false);
    }
    try {
      // Enter can arrive immediately after a paste, while the app is loading.
      const binding = app || await status.current;
      if (signal.aborted || !binding?.configured || !binding.enabled) return;
      const body = { url, ownerUserId: binding.ownerUserId, version: binding.version };
      if (analyze) {
        Object.assign(body, { question, projectId: context.projectId, model, includeMedia });
        if (paths.length) Object.assign(body, { workspaceRunId: context.workspaceRunId, paths });
      }
      const value = await api(endpoint + "/" + mode, {
        ...privateRequest, signal, method: "POST", body: JSON.stringify(body),
      });
      if (signal.aborted) return;
      if (!sameOwner(value, user) || value.appId !== binding.appId || value.version !== binding.version) return onClose();
      if (analyze && (value.model !== model ||
        typeof value.answer !== "string" || !value.answer.trim() || !value.requestId)) {
        setError(t("无法核对分析结果，请重试。", "Could not verify this response. Try again."));
        return;
      }
      setResult(value);
    } catch (err) {
      if (signal.aborted) return;
      if (stale(err)) return onClose();
      setError(err.message);
    } finally {
      clearTimeout(timer);
      if (operation.current === controller) {
        operation.current = null;
        setPending("");
      }
    }
  }

  return (
    <section className="composer feishu-reader" aria-label={t("飞书私有阅读", "Private Feishu reader")}
      onKeyDown={(e) => { if (e.key === "Escape") onClose(); }}>
      <div className="feishu-banner">
        <HarnessIcon name="lock" size={18} />
        <div className="feishu-identity" role="status">
          <strong>{!app ? t("飞书应用", "Feishu app")
            : !app.configured ? t("你还没有绑定飞书应用", "No Feishu app connected")
            : !enabled ? t("飞书应用已停用", "Feishu app disabled")
            : <>{t("应用身份", "App identity")} · <span data-i18n-skip="">{app.appId}</span> · {t("只读", "Read-only")}</>}</strong>
          <small>{t("由平台读取飞书，预览不调用模型。结果仅自己可见，不写入会话或草稿。", "The platform reads Feishu. Preview uses no model. Results are private and stay out of chat and drafts.")}</small>
        </div>
        {app && (enabled ?
          <button className="feishu-action" type="button" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
            {expanded ? t("收起权限", "Hide access") : t("查看权限", "View access")}
          </button> :
          <button className="feishu-action" type="button" onClick={() => { onClose(); openCredentialSettings("feishuApp"); }}>
            {t("配置应用", "Set up app")}
          </button>)}
        <IconButton label={t("关闭私有阅读", "Close private reader")} onClick={onClose}>
          <HarnessIcon name="close" size={16} />
        </IconButton>
      </div>
      {expanded && <div className="feishu-access">
        <strong data-i18n-skip="">{user.chineseName || user.loginName || user.id} · {projectName}</strong>
        <div>{t("所有项目自动使用你的应用。仅按应用已有权限读取当前链接和内嵌内容。", "Your app applies to all projects. Only this link and its embedded content are read, within existing permissions.")}</div>
      </div>}
      {result ? (
        <>
          <div ref={output} className="feishu-result" tabIndex={0} role="region"
            aria-label={answered ? t("私有分析结果", "Private analysis") : t("飞书原文", "Feishu document")}>
            <header>
              <strong data-i18n-skip="">{answered ? t("私有分析结果", "Private analysis") : result.title || t("飞书文档", "Feishu document")}</strong>
              <small role="status" className={result.partial ? "feishu-warning" : ""}>
                {result.partial ? t("部分内容未读取", "Partially read") : answered ? t("分析完成", "Analysis complete") : t("读取完成", "Read complete")}
              </small>
            </header>
            {answered && <small data-i18n-skip="">{result.model} · {projectName}</small>}
            {result.warnings?.map((warning, i) => <small key={i} className="feishu-warning" data-i18n-skip="">{warning}</small>)}
            <DocumentText text={answered ? result.answer : result.text || ""} />
            {!!result.items?.length && <ul>{result.items.map((item, index) => (
              <DocumentItem key={index} {...{ item, index, url, onClose }} version={result.version} ownerUserId={app.ownerUserId} />
            ))}</ul>}
          </div>
          <footer className="feishu-actions">
            {context.unavailable && <small>{context.unavailable}</small>}
            <button type="button" className="feishu-action" disabled={!!context.unavailable} onClick={() => ask()}>{t("提问", "Ask a question")}</button>
            <button type="button" className="feishu-action" disabled={!!context.unavailable} onClick={() => ask(true)}>{t("总结文档", "Summarize")}</button>
          </footer>
        </>
      ) : (
        <>
          <textarea ref={input} rows={3} aria-label={t("飞书链接", "Feishu link")} value={text} readOnly={!!pending}
            autoComplete="off" spellCheck={false}
            onChange={(event) => {
              const next = event.target.value;
              if (!next) return onClose();
              if (feishuDocumentURL(next) !== url) {
                setIncludeMedia(false);
                setFiles(null);
              }
              setText(next);
              if (app) setError("");
            }}
            onKeyDown={(event) => {
              if (event.key === "Enter" && !event.shiftKey && !event.nativeEvent.isComposing) {
                event.preventDefault();
                void submit(event.ctrlKey || event.metaKey ? "analyze" : "read");
              }
            }} />
          {enabled && url && !pending && (
            <div className="feishu-analysis">
              {context.unavailable ? <small>{context.unavailable}</small> : (
                <>
                  <div className="feishu-target">
                    <HarnessSelect ariaLabel={t("本次个人模型", "Personal model")} options={context.options}
                      value={model} placeholder={t("选择个人模型", "Choose a personal model")}
                      onChange={(e) => setModelChoice(e.target.value)} />
                    <small data-i18n-skip="">{projectName}</small>
                  </div>
                  <div className="feishu-options">
                    <button type="button" className="feishu-action" aria-pressed={includeMedia}
                      onClick={() => setIncludeMedia(!includeMedia)}>
                      <HarnessIcon name={includeMedia ? "check" : "image"} size={14} />
                      {t("分析图片和文本附件", "Include images and text files")}
                    </button>
                    {context.workspaceRunId && <button type="button" className="feishu-action" aria-expanded={files !== null}
                      onClick={() => setFiles(files === null ? "" : null)}>
                      <HarnessIcon name="paperclip" size={14} />
                      {t("添加项目代码", "Add project files")}
                    </button>}
                  </div>
                  {files !== null && <>
                    <small>{t("只从当前项目工作区读取下列文件。留空即可单独分析飞书文档。", "Only the listed files are read from this project workspace. Leave blank to analyze the document alone.")}</small>
                    <textarea className="feishu-paths" rows={2} value={files} onChange={(e) => setFiles(e.target.value)}
                      autoComplete="off" spellCheck={false} aria-label={t("项目文件路径", "Project file paths")}
                      placeholder={t("工作区相对路径，每行一个，最多 5 个文件", "Up to 5 workspace-relative file paths, one per line")} />
                    {pathError && <small role="alert">{pathError}</small>}
                  </>}
                  <small>{t("私有分析会把问题、文档和本次所选的可读资料交给模型提供方。数据留存规则由提供方决定。", "Analysis sends your question, document and selected accessible files to the model provider. Its data retention policy applies.")}</small>
                </>
              )}
            </div>
          )}
          {error && <div role="alert">{error}</div>}
          <footer className="feishu-actions">
            <small role="status">{!url ? t("请仅提供一个飞书云文档、知识库或电子表格的 HTTPS 链接。", "Enter one Feishu HTTPS link to a Docx, Wiki or Sheet.")
              : pending === "analyze" ? t("正在私有分析…", "Analyzing privately…")
              : pending === "read" ? t("正在读取原文…", "Reading…")
              : enabled ? context.unavailable ? null
                : question ? t("Ctrl / ⌘ + Enter 分析", "Ctrl / ⌘ + Enter to analyze") : t("在链接旁输入问题", "Add a question next to the link")
              : app ? t("请在个人配置中绑定并启用应用。", "Connect and enable your app in personal settings.")
              : !error && t("正在检查应用…", "Checking your app…")}</small>
            {pending ? (
              <button className="feishu-action" type="button" onClick={() => cancel(t("已取消。", "Canceled."))}>{t("取消", "Cancel")}</button>
            ) : (
              <>
                {enabled && url && !question && !context.unavailable &&
                  <button type="button" className="feishu-action" onClick={() => ask(true)}>{t("总结文档", "Summarize")}</button>}
                <button className="feishu-action" type="button" aria-label={t("私有读取", "Read privately")}
                  disabled={!enabled || !url} onClick={() => submit("read")}>{t("预览原文", "Preview")}</button>
                {enabled && url &&
                  <button className="feishu-action feishu-primary" type="button" aria-keyshortcuts="Control+Enter Meta+Enter"
                    disabled={!canAnalyze} onClick={() => submit("analyze")}>{t("私有分析", "Analyze privately")}</button>}
              </>
            )}
          </footer>
        </>
      )}
    </section>
  );
}
