import { canChatInProject } from "./api";
import { uiText as t } from "./display-copy";
import { EXECUTORS, personalEngineConfigured, validCustomModelID } from "./engines";

const supportedEngines = new Set(EXECUTORS.map(({ id }) => id).filter((id) => !["codebuddy", "cursor"].includes(id)));

export function feishuQuestion(text, url) {
  if (!url) return "";
  // Strip only the resource link and its surrounding punctuation. A pasted
  // Markdown link is a document reference, not an instruction to the model.
  const withoutLink = text.replace(/\[[^\]\n]*\]\((https:\/\/[^\s)]+)\)/g,
    (all, href) => href === url ? "" : all).replace(url, "");
  return withoutLink.replace(/^[\s.:,;。，；：()（）<>]+|[\s.:,;。，；：()（）<>]+$/g, "").trim();
}

export function feishuPaths(value) {
  const paths = value.split(/\r?\n/).map((line) => line.trim()).filter(Boolean);
  if (paths.length > 5) return { error: t("最多选择 5 个文件。", "Choose up to 5 files.") };
  if (paths.some((path) => /[\\:*?\x00-\x1f\x7f]/.test(path) || path.startsWith("~") ||
    path.split("/").some((part) => !part || part === "." || part === ".."))) {
    return { error: t("请逐行输入工作区相对路径，使用 / 分隔目录。", "Enter one workspace-relative path per line, using / between directories.") };
  }
  return { paths };
}

// The combined catalog comes from /api/assistant/models without runner probes.
// The single-executor catalog may instead belong to a machine login.
function personalModels(chat) {
  const personal = !chat.sponsored && chat.modelCredentialSource !== "执行机器本机登录";
  const entries = [...(chat.modelCatalog || []), ...(personal ? chat.models : [])];
  if (personal && chat.canEnterCustomModel && chat.model && !entries.some((entry) => entry.id === chat.model)) {
    entries.push({ id: chat.model, engine: chat.executor });
  }
  const choices = new Map();
  for (const entry of entries) {
    const id = entry.id || "";
    const [engine, ...parts] = id.split(":");
    const model = parts.join(":");
    if (!supportedEngines.has(engine) || !validCustomModelID(model) ||
        /^(default|auto|sonnet|haiku|opus)$/i.test(model) || /[?#%]|\.\./.test(model) ||
        !personalEngineConfigured(chat.user, engine) ||
        entry.disabled || entry.unavailable || (entry.engine && entry.engine !== engine)) continue;
    choices.set(id, { value: id, label: id, meta: entry.name, asTyped: true });
  }
  const current = personal && choices.has(chat.model) && chat.model.startsWith(chat.executor + ":") ? chat.model : "";
  return { current, options: [...choices.values()] };
}

// Only explicit file selection needs a workspace. A missing or stale snapshot
// must never block a platform-side document analysis.
function codeWorkspace({ activeId, session, projectId, workspaceExecution: run, workspaceExecutionError }) {
  const id = session?.workspaceRunId || session?.runId;
  if (!id || !projectId || activeId !== session.id || session.projectId !== projectId ||
      workspaceExecutionError || run?.projectId !== projectId ||
      (run.runId && run.runId !== id) || (run.workspaceRunId && run.workspaceRunId !== id)) return "";
  return id;
}

export function feishuContext(chat) {
  const { user, session, projectId } = chat;
  const project = chat.projects.find((row) => row.id === projectId);
  const models = personalModels(chat);
  let unavailable;
  if (!projectId) {
    unavailable = t("私有分析需要项目对话。个人对话可以预览原文。", "Analysis needs a project chat. You can preview the document here.");
  } else if (chat.local || chat.readOnly || session?.shared || !project || !canChatInProject(project, user)) {
    unavailable = t("请在本人可用的项目对话中分析。", "Use a project conversation you can write to.");
  } else if (chat.activeId && (chat.activeId !== session?.id || session.projectId !== projectId)) {
    unavailable = t("请等待当前项目会话加载完成。", "Wait for the current project conversation to load.");
  } else if (!models.options.length) {
    unavailable = t("请在个人配置中添加使用本人 API 凭据的模型。", "Add a model with your own API credentials in personal settings.");
  }
  return { projectId, workspaceRunId: codeWorkspace(chat), ...models, unavailable };
}
