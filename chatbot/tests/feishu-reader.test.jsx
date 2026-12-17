import React from "react";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import App from "../src/App";
import { feishuDocumentURL, hasFeishuLink } from "../src/feishu-link";

const chat = {};
vi.mock("../src/useChat.js", () => ({ useChat: () => chat }));
vi.mock("../src/useLocalConversations.js", () => ({ useLocalConversations: (value) => value }));
vi.mock("../src/runs.js", async (original) => ({ ...(await original()), useConversationRuns: () => [] }));
vi.mock("mermaid", () => ({ default: { initialize: vi.fn() } }));

const binding = { appId: "cli_test", version: 2, ownerUserId: 17, configured: true, enabled: true };
const base = "/api/me/feishu-app";
const url = "https://tenant.feishu.cn/wiki/Document12?sheet=s1&range=A1%3AB2";
const message = "请总结这份文档 " + url + "。";
const documentData = {
  ...binding, title: "课程", text: "私有正文\n| 标题 | 数量 |\n| 第一节 | 6 |\n<img src='https://example.com'>",
  partial: true, items: [
    { kind: "table", name: "内嵌表格", status: "available" },
    { kind: "attachment", name: "未授权文件", status: "denied", detail: "禁止导出" },
    { kind: "image", name: "图示", status: "available", mediaRef: "img" },
    { kind: "attachment", name: "表格.pdf", status: "available", mediaRef: "file" },
  ],
};
const json = (value, status = 200) => ({ ok: status === 200, status, json: async () => value });
let status, read, media, analyze;
const editor = () => screen.getByLabelText("消息");
const paste = () => fireEvent.paste(editor(), {
  clipboardData: { getData: () => message, items: [{ kind: "file", getAsFile: () => new File(["file"], "x.png") }] },
});
const send = () => fireEvent.click(screen.getByLabelText("私有读取"));
const close = () => fireEvent.click(screen.getByLabelText("关闭私有阅读"));
const ready = () => screen.findByText(/cli_test/);

beforeEach(() => {
  for (const key of Object.keys(chat)) delete chat[key];
  Object.assign(chat, {
    user: { id: 17, loginName: "owner" }, users: [], projects: [{ id: "p1", name: "项目", ownerId: 17 }],
    models: [], executors: [], executor: "codebuddy", sessions: [], session: null, activeId: null,
    projectId: "", generation: null, live: { answer: "", thinking: "", tools: [], activity: [] },
    ready: true, busy: false, submitting: false, readOnly: false, error: "", send: vi.fn(async () => true), edit: vi.fn(),
    setError: vi.fn(), local: false,
  });
  status = vi.fn(async () => json(binding));
  read = vi.fn(async () => json(documentData));
  analyze = vi.fn(async (options) => {
    const request = JSON.parse(options.body);
    return json({ ...binding, requestId: "analysis-1", answer: "仅自己的答案", model: request.model,
      partial: true, warnings: ["附件不可读"] });
  });
  media = vi.fn(async () => ({ ok: true, status: 200, blob: async () => new Blob(["image"], { type: "image/png" }) }));
  vi.stubGlobal("fetch", vi.fn(async (path, options) => {
    if (path === base) return status(options);
    if (path === base + "/read") return read(options);
    if (path === base + "/media") return media(options);
    if (path === base + "/analyze") return analyze(options);
    return json([]);
  }));
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

test("extracts only one supported HTTPS link without dropping a limited sheet range", () => {
  expect(feishuDocumentURL(message)).toBe(url);
  expect(feishuDocumentURL("[文档](https://feishu.cn/docx/test#block)")).toBe("https://feishu.cn/docx/test#block");
  expect(feishuDocumentURL("查看 https://abc.feishu.cn/sheets/t?sheet=tab&range=A1:B2")).toBe("https://abc.feishu.cn/sheets/t?sheet=tab&range=A1:B2");
  for (const value of [url + " " + url, url + "&access_token=private", "https://x.feishu.cn/docx/../wiki/t",
    "http://a.feishu.cn/wiki/example", "https://bad:secret@a.feishu.cn/docx/t", "https://tenant.feishu.cn/base/token"]) {
    expect(hasFeishuLink(value)).toBe(true);
    expect(feishuDocumentURL(value)).toBeNull();
  }
  expect(hasFeishuLink("https://notfeishu.cn/wiki/ok")).toBe(false);
});

test("pasted content bypasses ordinary generation, uploads, queues, storage and markup rendering", async () => {
  Object.assign(chat, { projectId: "p1", busy: true, executor: "", local: true });
  render(<App />);
  paste();
  await ready();
  expect(read).not.toHaveBeenCalled();
  expect(screen.queryByLabelText("排队发送")).toBeNull();
  expect(screen.getByLabelText("飞书链接")).toHaveValue(message);
  fireEvent.click(screen.getByText("查看权限"));
  expect(screen.getByText("owner · 项目")).toBeInTheDocument();
  fireEvent.keyDown(screen.getByLabelText("飞书链接"), { key: "Enter" });
  expect(await screen.findByText("部分内容未读取")).toBeInTheDocument();
  expect(screen.getByRole("cell", { name: "第一节" })).toBeInTheDocument();
  expect(screen.getByText("禁止导出")).toBeInTheDocument();
  expect(screen.queryByRole("img")).toBeNull();
  expect(read).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({
    method: "POST", body: JSON.stringify({ url, ownerUserId: 17, version: 2 }), cache: "no-store", credentials: "same-origin",
  }));
  expect(media).not.toHaveBeenCalled();
  expect(chat.send).not.toHaveBeenCalled();
  expect(fetch.mock.calls.some(([path]) => path.includes("attachments"))).toBe(false);
  expect(JSON.stringify(localStorage)).not.toMatch(/Document12|私有正文|cli_test/);
  close();
  expect(editor()).toHaveValue("");
});

test("fetches only selected media by original index and releases preview on account change", async () => {
  const revoke = vi.spyOn(URL, "revokeObjectURL");
  const view = render(<App />);
  fireEvent.change(editor(), { target: { value: message } });
  await ready();
  send();
  fireEvent.click(await screen.findByText("查看图片"));
  expect(await screen.findByAltText("图示")).toHaveAttribute("src", "blob:test");
  expect(JSON.parse(media.mock.calls[0][0].body)).toEqual({ url, ownerUserId: 17, version: 2, index: 2, mediaRef: "img" });
  fireEvent.click(screen.getByText("下载附件"));
  await waitFor(() => expect(revoke).toHaveBeenCalledTimes(1));
  expect(JSON.parse(media.mock.calls[1][0].body)).toEqual({ url, ownerUserId: 17, version: 2, index: 3, mediaRef: "file" });
  chat.user = { id: 18 };
  view.rerender(<App />);
  expect(screen.queryByText(/私有正文/)).toBeNull();
  expect(editor()).toHaveValue("");
  expect(revoke).toHaveBeenCalledTimes(2);
  expect(JSON.stringify(localStorage)).not.toContain("Document12");
});

test.each(["project", "session", "close", "pagehide", "storage"])("discards a late response on %s", async (change) => {
  let finish;
  read.mockImplementation(() => new Promise((resolve) => { finish = resolve; }));
  const view = render(<App />);
  paste();
  await ready();
  send();
  if (change === "close") close();
  if (change === "project") chat.projectId = "p1";
  if (change === "session") Object.assign(chat, { activeId: "second", session: { id: "second", messages: [] } });
  if (change === "pagehide") fireEvent(window, new Event("pagehide"));
  if (change === "storage") fireEvent(window, new StorageEvent("storage", { key: "agentflow.feishu-app-changed" }));
  view.rerender(<App />);
  expect(read.mock.calls[0][0].signal.aborted).toBe(true);
  await act(async () => finish(json(documentData)));
  expect(screen.queryByText(/私有正文/)).toBeNull();
  expect(editor()).toHaveValue("");
});

test.each([false, true])("missing or disabled apps lead to personal settings without exposing a link (%s)", async (configured) => {
  const parent = { postMessage: vi.fn() };
  vi.stubGlobal("parent", parent);
  status.mockResolvedValue(json({ configured, enabled: false, ownerUserId: 17 }));
  render(<App />);
  paste();
  const button = await screen.findByText("配置应用");
  expect(screen.getByLabelText("私有读取")).toBeDisabled();
  fireEvent.click(button);
  expect(parent.postMessage).toHaveBeenCalledWith({ type: "agentflow-chat-open-view", view: "settings", credential: "feishuApp" }, location.origin);
  expect(JSON.stringify(parent.postMessage.mock.calls)).not.toContain("Document12");
  expect(read).not.toHaveBeenCalled();
  expect(chat.send).not.toHaveBeenCalled();
});

test("wrong identity and rotated binding never reveal another user's document", async () => {
  render(<App />);
  for (const mismatch of [{ ownerUserId: 18 }, { appId: "another" }, { version: 3 }]) {
    read.mockResolvedValueOnce(json({ ...documentData, ...mismatch }));
    paste();
    await ready();
    send();
    await screen.findByLabelText("消息");
    expect(screen.queryByText(/私有正文/)).toBeNull();
  }
  status.mockResolvedValueOnce(json({ ...binding, ownerUserId: 18 }));
  paste();
  await screen.findByLabelText("消息");
  expect(read).toHaveBeenCalledTimes(3);
});

test("denials stay private and closing restores the ordinary draft", async () => {
  read.mockResolvedValueOnce(json({ error: "应用无权读取文档" }, 403));
  render(<App />);
  fireEvent.change(editor(), { target: { value: "普通草稿" } });
  paste();
  await ready();
  send();
  expect(await screen.findByRole("alert")).toHaveTextContent("应用无权读取文档");
  close();
  expect(editor()).toHaveValue("普通草稿");
  expect(chat.send).not.toHaveBeenCalled();
  fireEvent.click(screen.getByLabelText("发送消息"));
  expect(chat.send).toHaveBeenCalledWith(expect.objectContaining({ text: "普通草稿" }));
});

test("changing an existing message to a Feishu URL opens the reader without editing the transcript", async () => {
  Object.assign(chat, { activeId: "current", session: { id: "current", messages: [{ role: "user", content: "历史消息" }] } });
  render(<App />);
  fireEvent.click(screen.getByLabelText("编辑消息"));
  fireEvent.change(screen.getByDisplayValue("历史消息"), { target: { value: url } });
  fireEvent.click(screen.getByText("私有读取"));
  await ready();
  send();
  expect(await screen.findByText(/私有正文/)).toBeInTheDocument();
  expect(chat.edit).not.toHaveBeenCalled();
  expect(chat.send).not.toHaveBeenCalled();
  close();
  expect(screen.getByText("历史消息")).toBeInTheDocument();
});

test("an account change during media access clears the private reader", async () => {
  media.mockResolvedValueOnce(json({ code: "feishu_account_changed", error: "请刷新页面" }, 403));
  render(<App />);
  paste();
  await ready();
  send();
  fireEvent.click(await screen.findByText("查看图片"));
  await screen.findByLabelText("消息");
  expect(screen.queryByText(/私有正文/)).toBeNull();
});

test("an untrusted image cannot load active content and a late attachment cannot download", async () => {
  const create = vi.spyOn(URL, "createObjectURL");
  media.mockResolvedValueOnce({ ok: true, blob: async () => new Blob(["<svg/>"], { type: "image/svg+xml" }) });
  let finish;
  media.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
  render(<App />);
  paste();
  await ready();
  send();
  fireEvent.click(await screen.findByText("查看图片"));
  expect(await screen.findByRole("alert")).toHaveTextContent("不支持预览");
  fireEvent.click(screen.getByText("下载附件"));
  close();
  expect(media.mock.calls[1][0].signal.aborted).toBe(true);
  await act(async () => finish({ ok: true, blob: async () => new Blob(["download"]) }));
  expect(create).not.toHaveBeenCalled();
});

test("Enter immediately after paste waits for the owner check before reading", async () => {
  let authorize;
  status.mockImplementation(() => new Promise((resolve) => { authorize = resolve; }));
  render(<App />);
  paste();
  fireEvent.keyDown(screen.getByLabelText("飞书链接"), { key: "Enter" });
  expect(read).not.toHaveBeenCalled();
  await act(async () => authorize(json(binding)));
  const output = await screen.findByRole("region", { name: "飞书原文" });
  expect(output).toHaveFocus();
  fireEvent.keyDown(output, { key: "Escape" });
  expect(screen.queryByText(/私有正文/)).toBeNull();
  expect(chat.send).not.toHaveBeenCalled();
});

const model = "codex:gpt-5.5";
function projectChat(extra = {}) {
  Object.assign(chat, {
    user: { ...chat.user, codexApiKeyConfigured: true, claudeCodeApiKeyConfigured: true },
    executor: "codex", model, models: [{ id: model, engine: "codex", name: "GPT" }],
    projectId: "p1",
    ...extra,
  });
  return render(<App />);
}
const ask = () => fireEvent.click(screen.getByText("私有分析"));
const shortcut = (modifier = "ctrlKey") => fireEvent.keyDown(screen.getByLabelText("飞书链接"), { key: "Enter", [modifier]: true });

test("analysis is an explicit single private request with no chat history, persistence or media by default", async () => {
  projectChat();
  paste();
  await ready();
  expect(screen.getByText(/数据留存规则由提供方决定/)).toBeInTheDocument();
  expect(screen.getByText(/由平台读取飞书，预览不调用模型/)).toBeInTheDocument();
  expect(screen.queryByText("添加项目代码")).toBeNull();
  expect(analyze).not.toHaveBeenCalled();
  ask();
  expect(await screen.findByText("仅自己的答案")).toBeInTheDocument();
  expect(screen.getByText("附件不可读")).toBeInTheDocument();
  expect(screen.getByText("部分内容未读取")).toBeInTheDocument();
  expect(JSON.parse(analyze.mock.calls[0][0].body)).toEqual({
    ownerUserId: 17, version: 2, url, question: "请总结这份文档", projectId: "p1", model, includeMedia: false,
  });
  expect(analyze).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ method: "POST", cache: "no-store", credentials: "same-origin", redirect: "error" }));
  expect(read).not.toHaveBeenCalled();
  expect(media).not.toHaveBeenCalled();
  expect(chat.send).not.toHaveBeenCalled();
  expect(JSON.stringify(localStorage)).not.toMatch(/Document12|仅自己的答案|请总结这份文档/);
  close();
  expect(editor()).toHaveValue("");
});

test("preview of a link alone offers an editable summary and requires an explicit shortcut to submit", async () => {
  projectChat();
  fireEvent.change(editor(), { target: { value: url } });
  await ready();
  expect(screen.getByText("私有分析")).toBeDisabled();
  shortcut();
  fireEvent.keyDown(screen.getByLabelText("飞书链接"), { key: "Enter" });
  await screen.findByText(/私有正文/);
  expect(analyze).not.toHaveBeenCalled();
  fireEvent.click(screen.getByText("总结文档"));
  expect(screen.getByLabelText("飞书链接").value).toContain("请总结这份文档的要点");
  expect(analyze).not.toHaveBeenCalled();
  shortcut("metaKey");
  await screen.findByText("仅自己的答案");
  expect(analyze).toHaveBeenCalledOnce();
  expect(JSON.parse(analyze.mock.calls[0][0].body).question).toContain("请总结这份文档的要点");
});

function projectWorkspace(extra = {}) {
  return projectChat({
    activeId: "locked", session: { id: "locked", messages: [], workspaceRunId: "ws1", projectId: "p1" },
    workspaceExecution: { projectId: "p1", runId: "ws1" },
    ...extra,
  });
}

test("only explicit file consent adds the current project workspace and checked paths to one request", async () => {
  projectWorkspace();
  paste();
  await ready();
  fireEvent.click(screen.getByText("分析图片和文本附件"));
  fireEvent.click(screen.getByText("添加项目代码"));
  expect(screen.getByText(/只从当前项目工作区读取下列文件/)).toBeInTheDocument();
  const paths = screen.getByLabelText("项目文件路径");
  for (const value of ["/root/file", "../file", "a/../b", "C:\\file", "1\n2\n3\n4\n5\n6"]) {
    fireEvent.change(paths, { target: { value } });
    expect(screen.getByText("私有分析")).toBeDisabled();
    shortcut();
    expect(analyze).not.toHaveBeenCalled();
  }
  fireEvent.change(paths, { target: { value: "src/a.js\nREADME.md" } });
  shortcut();
  await screen.findByText("仅自己的答案");
  expect(JSON.parse(analyze.mock.calls[0][0].body)).toEqual({
    ownerUserId: 17, version: 2, url, question: "请总结这份文档", projectId: "p1", model,
    workspaceRunId: "ws1", includeMedia: true, paths: ["src/a.js", "README.md"],
  });
  fireEvent.click(screen.getByText("总结文档"));
  expect(screen.getByText("分析图片和文本附件")).toHaveAttribute("aria-pressed", "false");
  ask();
  await screen.findByText("仅自己的答案");
  const second = JSON.parse(analyze.mock.calls[1][0].body);
  expect(second.includeMedia).toBe(false);
  expect(second).not.toHaveProperty("workspaceRunId");
  expect(second).not.toHaveProperty("paths");
});

test.each(["shared", "machine"])("requires an explicit personal catalog choice instead of %s credentials", async (source) => {
  const alt = "claude-code:claude-sonnet-4-6";
  projectChat({
    sponsored: source === "shared", modelCredentialSource: source === "shared" ? "平台共享模型" : "执行机器本机登录",
    modelCatalog: [alt, "codex:default", "codex:unavailable", "claude-code:haiku", "codex:opus",
      "claude-code:sonnet", "codebuddy:shared", "cursor:pro", "gpt-5", "agy:gemini-2.5-flash"].map((id) => ({ id, unavailable: id === "codex:unavailable" })),
  });
  paste();
  await ready();
  expect(screen.getByText("私有分析")).toBeDisabled();
  shortcut();
  expect(analyze).not.toHaveBeenCalled();
  fireEvent.click(screen.getByText("选择个人模型"));
  const options = screen.getAllByRole("option");
  expect(options).toHaveLength(1);
  expect(options[0]).toHaveTextContent(alt);
  fireEvent.click(options[0]);
  ask();
  await screen.findByText("仅自己的答案");
  expect(JSON.parse(analyze.mock.calls[0][0].body).model).toBe(alt);
});

test.each([
  { projectId: "" }, { session: { shared: true, messages: [] } },
  { activeId: "changed", session: { id: "other", messages: [], projectId: "p1" } },
  { activeId: "foreign", session: { id: "foreign", messages: [], projectId: "other-project" } },
  { projects: [{ id: "p1", ownerId: 42, members: [] }] },
])("protects the project and session boundary while keeping the private preview", async (extra) => {
  projectChat(extra);
  paste();
  await ready();
  shortcut();
  expect(analyze).not.toHaveBeenCalled();
  expect(screen.getByLabelText("私有读取")).toBeEnabled();
});

test.each(["cancel", "owner", "project", "session", "lost model", "disable", "timeout"])("ignores late analysis after %s", async (what) => {
  let finish;
  analyze.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
  const view = projectChat();
  paste();
  await ready();
  if (what === "timeout") vi.useFakeTimers();
  ask();
  if (what === "cancel") fireEvent.click(screen.getByText("取消"));
  if (what === "owner") chat.user = { id: 91 };
  if (what === "project") chat.projectId = "p2";
  if (what === "session") Object.assign(chat, { activeId: "other", session: { id: "other", messages: [], projectId: "p1" } });
  if (what === "lost model") chat.user = { ...chat.user, codexApiKeyConfigured: false };
  if (what === "disable") fireEvent(window, new StorageEvent("storage", { key: "agentflow.feishu-app-changed" }));
  if (what === "timeout") {
    act(() => vi.advanceTimersByTime(125000));
    expect(screen.getByRole("alert")).toHaveTextContent("请求超时");
  }
  view.rerender(<App />);
  expect(analyze.mock.calls[0][0].signal.aborted).toBe(true);
  await act(async () => finish(json({ ...binding, requestId: "stale", model, answer: "迟到的结果" })));
  expect(screen.queryByText("迟到的结果")).toBeNull();
  expect(chat.send).not.toHaveBeenCalled();
});

test("denied or mismatched answers cannot replace the current private context", async () => {
  projectChat();
  paste();
  await ready();
  analyze.mockResolvedValueOnce(json({ error: "访问已撤销" }, 403));
  ask();
  expect(await screen.findByRole("alert")).toHaveTextContent("访问已撤销");
  analyze.mockResolvedValueOnce(json({ ...binding, requestId: "unknown", model: "codex:other", answer: "错误模型" }));
  ask();
  await screen.findByText(/无法核对分析结果/);
  expect(screen.queryByText("错误模型")).toBeNull();
  analyze.mockResolvedValueOnce(json({ ...binding, version: 3, requestId: "old", model, answer: "旧版本" }));
  ask();
  await screen.findByLabelText("消息");
  expect(screen.queryByText("旧版本")).toBeNull();
});

test("English analysis explains platform reading and provider retention", async () => {
  const lang = document.documentElement.dataset.lang;
  document.documentElement.dataset.lang = "en";
  try {
    projectChat({ sandboxProfileId: "linux", sandboxes: [{ id: "linux", driver: "bwrap", projectId: "p1" }] });
    paste();
    await ready();
    expect(screen.getByText(/Its data retention policy applies/)).toBeInTheDocument();
    expect(screen.getByText(/The platform reads Feishu/)).toBeInTheDocument();
    expect(screen.queryByText("Add project files")).toBeNull();
    fireEvent.click(screen.getByText("Analyze privately"));
    await screen.findByText("仅自己的答案");
    expect(JSON.parse(analyze.mock.calls[0][0].body)).not.toHaveProperty("sandbox");
  } finally {
    if (lang == null) delete document.documentElement.dataset.lang;
    else document.documentElement.dataset.lang = lang;
  }
});

test.each([
  ["no Runner", { machinesReady: false, machines: [], machineError: "服务不可用" }],
  ["offline Runner", { defaultRunnerId: "offline", machines: [{ id: "offline", ownerUserId: 17, status: "offline" }] }],
  ["shared Runner", { defaultRunnerId: "shared", machines: [{ id: "shared", ownerUserId: 42, status: "online" }] }],
  ["missing sandbox", { sandboxProfileId: "missing", sandboxes: [], machineSaving: true, sandboxBusy: true }],
])("analyzes on the platform with %s and no workspace metadata", async (_, extra) => {
  projectChat(extra);
  paste();
  await ready();
  shortcut();
  await screen.findByText("仅自己的答案");
  expect(JSON.parse(analyze.mock.calls[0][0].body)).toEqual({
    ownerUserId: 17, version: 2, url, question: "请总结这份文档", projectId: "p1", model, includeMedia: false,
  });
  expect(fetch.mock.calls.some(([path]) => /runner-check|\/runners|\/sandboxes/.test(path))).toBe(false);
});

test.each([
  { workspaceExecution: null },
  { workspaceExecutionError: "工作区暂时不可用" },
  { workspaceExecution: { projectId: "other" } },
  { workspaceExecution: { projectId: "p1", runId: "other" } },
  { workspaceExecution: { projectId: "p1", workspaceRunId: "other" } },
])("a missing or mismatched workspace only removes the file option", async (extra) => {
  projectWorkspace(extra);
  paste();
  await ready();
  expect(screen.queryByText("添加项目代码")).toBeNull();
  ask();
  await screen.findByText("仅自己的答案");
  const body = JSON.parse(analyze.mock.calls[0][0].body);
  expect(body).not.toHaveProperty("paths");
  expect(body).not.toHaveProperty("workspaceRunId");
});

test.each([false, true])("workspace changes cancel only requests with selected code (%s)", async (withCode) => {
  let finish;
  analyze.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
  const view = projectWorkspace();
  paste();
  await ready();
  fireEvent.click(screen.getByText("添加项目代码"));
  if (withCode) fireEvent.change(screen.getByLabelText("项目文件路径"), { target: { value: "src/a.js" } });
  ask();
  Object.assign(chat, { defaultRunnerId: "other", sandboxProfileId: "changed", workspaceExecution: null,
    modelCredentialSource: "执行机器本机登录", modelCatalog: chat.models });
  view.rerender(<App />);
  expect(analyze.mock.calls[0][0].signal.aborted).toBe(withCode);
  await act(async () => finish(json({ ...binding, requestId: "id", model, answer: "独立分析结果" })));
  if (withCode) expect(screen.queryByText("独立分析结果")).toBeNull();
  else {
    expect(screen.getByText("独立分析结果")).toBeInTheDocument();
    expect(JSON.parse(analyze.mock.calls[0][0].body)).not.toHaveProperty("workspaceRunId");
  }
});
