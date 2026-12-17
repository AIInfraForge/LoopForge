import React, { useLayoutEffect, useRef, useState } from "react";
import { api } from "./api";
import { openCredentialSettings } from "./credentials";
import { uiText as t } from "./display-copy";
import { feishuDocumentURL } from "./feishu-link";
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
export default function FeishuReader({ initialText, caret, user, projectName, onClose }) {
  const [text, setText] = useState(initialText);
  const [app, setApp] = useState(null);
  const [result, setResult] = useState(null);
  const [reading, setReading] = useState(false);
  const [error, setError] = useState("");
  const [expanded, setExpanded] = useState(false);
  const input = useRef(null);
  const output = useRef(null);
  const request = useRef(null);
  const status = useRef(null);
  const url = feishuDocumentURL(text);
  const enabled = app?.configured && app.enabled;

  useLayoutEffect(() => {
    if (result) output.current?.focus({ preventScroll: true });
  }, [result]);

  useLayoutEffect(() => {
    input.current.focus({ preventScroll: true });
    input.current.setSelectionRange(caret, caret);
    const controller = new AbortController();
    const { signal } = controller;
    request.current = controller;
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
      window.removeEventListener("message", changed);
      window.removeEventListener("storage", storage);
      window.removeEventListener("pagehide", onClose);
    };
  }, [onClose, user?.id, user?.isGuest]);

  async function read() {
    if (!url || reading || (app && !enabled) || (!app && error)) return;
    const { signal } = request.current;
    setReading(true);
    setError("");
    try {
      // Enter can arrive immediately after a paste, while the app is loading.
      const binding = app || await status.current;
      if (signal.aborted || !binding?.configured || !binding.enabled) return;
      const value = await api(endpoint + "/read", {
        ...privateRequest, signal, method: "POST", body: JSON.stringify({ url, ownerUserId: binding.ownerUserId, version: binding.version }),
      });
      if (signal.aborted) return;
      if (!sameOwner(value, user) || value.appId !== binding.appId || value.version !== binding.version) return onClose();
      setResult(value);
    } catch (err) {
      if (signal.aborted) return;
      if (stale(err)) return onClose();
      setError(err.message);
    } finally {
      if (!signal.aborted) setReading(false);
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
          <small>{t("仅自己可见，不写入会话或发送给模型。", "Private to you. Never sent to chat or the model.")}</small>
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
        <div ref={output} className="feishu-result" tabIndex={0} role="region" aria-label={t("飞书原文", "Feishu document")}>
          <header>
            <strong data-i18n-skip="">{result.title || t("飞书文档", "Feishu document")}</strong>
            <small role="status" className={result.partial ? "feishu-warning" : ""}>
              {result.partial ? t("部分内容未读取", "Partially read") : t("读取完成", "Read complete")}
            </small>
          </header>
          <DocumentText text={result.text || ""} />
          {!!result.items?.length && <ul>{result.items.map((item, index) => (
            <DocumentItem key={index} {...{ item, index, url, onClose }} version={result.version} ownerUserId={app.ownerUserId} />
          ))}</ul>}
        </div>
      ) : (
        <>
          <textarea ref={input} rows={3} aria-label={t("飞书链接", "Feishu link")} value={text} readOnly={reading}
            autoComplete="off" spellCheck={false}
            onChange={(event) => {
              if (!event.target.value) return onClose();
              setText(event.target.value);
              if (app) setError("");
            }}
            onKeyDown={(event) => {
              if (event.key === "Enter" && !event.shiftKey && !event.nativeEvent.isComposing) {
                event.preventDefault();
                void read();
              }
            }} />
          {error && <div role="alert">{error}</div>}
          <footer className="composer-toolbar">
            <small>{!url ? t("请仅提供一个飞书云文档、知识库或电子表格的 HTTPS 链接。", "Enter one Feishu HTTPS link to a Docx, Wiki or Sheet.")
              : reading ? t("正在读取原文…", "Reading…")
              : enabled ? t("只读取链接，不处理附带的提问。", "Only the link is read. Questions are not processed.")
              : app ? t("请在个人配置中绑定并启用应用。", "Connect and enable your app in personal settings.")
              : !error && t("正在检查应用…", "Checking your app…")}</small>
            <span className="toolbar-spacer" />
            <button className="send-button" type="button" aria-label={t("私有读取", "Read privately")}
              disabled={!enabled || !url || reading} onClick={read}>
              <HarnessIcon name="chat-send" size={20} />
            </button>
          </footer>
        </>
      )}
    </section>
  );
}
