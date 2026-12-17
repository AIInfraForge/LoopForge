import { canChatInProject } from "./api";
import { uiText as t } from "./display-copy";
import { EXECUTORS, personalEngineConfigured, validCustomModelID } from "./engines";
import { executionLocked } from "./execution-target";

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

export function feishuDriver(driver) {
  if (["native", "seatbelt", "bwrap"].includes(driver)) return "native";
  return driver || "docker";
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

export function feishuContext(chat) {
  const { user, session, projectId } = chat;
  const workspaceRunId = session?.workspaceRunId || session?.runId || "";
  const target = executionLocked(session) ? session?.executionTarget : null;
  const runnerId = target ? (target.pool === "runner" ? target.runnerId : "") : (chat.defaultRunnerId || "");
  const machine = chat.machines?.find((row) => row.id === runnerId);
  const profile = chat.workspaceSandbox || (chat.sandboxProfileId && chat.sandboxes?.find((row) => row.id === chat.sandboxProfileId));
  const sandbox = feishuDriver(profile?.driver);
  const project = chat.projects.find((row) => row.id === projectId);
  const workspace = chat.workspaceExecution;
  const mismatchedWorkspace = workspaceRunId && workspace && (
    (workspace.projectId && workspace.projectId !== projectId) ||
    (workspace.executionMode === "runner" && workspace.executionPool !== "cloud" && workspace.executionRunnerId !== runnerId) ||
    ((workspace.executionMode === "cloud" || workspace.executionPool === "cloud") && !!runnerId)
  );
  const models = personalModels(chat);
  let unavailable;
  if (!projectId) {
    unavailable = t("私有分析需要项目对话。个人对话可以预览原文。", "Analysis needs a project chat. You can preview the document here.");
  } else if (chat.local || chat.readOnly || session?.shared || !project || !canChatInProject(project, user)) {
    unavailable = t("请在本人可用的项目对话中分析。", "Use a project conversation you can write to.");
  } else if (!chat.ready || !chat.machinesReady || chat.machineSaving || chat.sandboxBusy ||
      (chat.activeId && chat.activeId !== session?.id) || (workspaceRunId && !chat.workspaceExecution)) {
    unavailable = t("暂时无法确认当前执行环境。", "The execution environment is not confirmed yet.");
  } else if (mismatchedWorkspace || (executionLocked(session) && !["cloud", "runner"].includes(target?.pool)) ||
      (target?.pool === "runner" && !runnerId) || chat.machineError || chat.workspaceExecutionError ||
      (chat.sandboxProfileId && !profile) || !["docker", "native"].includes(sandbox)) {
    unavailable = t("执行环境不可用，请检查机器和沙箱。", "Check the selected machine and sandbox.");
  } else if (runnerId && (machine?.ownerUserId !== user.id || machine.status !== "online" || machine.sharedProjectIds?.length)) {
    unavailable = t("请选择本人未共享的在线执行机器或 LoopForge 云端。", "Choose your own unshared online machine or LoopForge Cloud.");
  } else if (!models.options.length) {
    unavailable = t("请在个人配置中添加支持的个人模型。共享模型和机器登录不用于私有分析。", "Add a supported personal model in settings. Shared models and machine logins cannot be used.");
  }
  return {
    projectId, runnerId, sandbox, workspaceRunId, ...models, unavailable,
    machineLabel: runnerId ? machine?.name || runnerId : t("LoopForge 云端", "LoopForge Cloud"),
  };
}
