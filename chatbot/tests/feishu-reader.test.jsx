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
let status, read, media;
const editor = () => screen.getByLabelText("消息");
const paste = () => fireEvent.paste(editor(), {
  clipboardData: { getData: () => message, items: [{ kind: "file", getAsFile: () => new File(["file"], "x.png") }] },
});
const send = () => fireEvent.click(screen.getByLabelText("私有读取"));
const close = () => fireEvent.click(screen.getByLabelText("关闭私有阅读"));
const ready = () => screen.findByText(/cli_test/);

beforeEach(() => {
  Object.assign(chat, {
    user: { id: 17, loginName: "owner" }, users: [], projects: [{ id: "p1", name: "项目", ownerId: 17 }],
    models: [], executors: [], executor: "codebuddy", sessions: [], session: null, activeId: null,
    projectId: "", generation: null, live: { answer: "", thinking: "", tools: [], activity: [] },
    ready: true, busy: false, submitting: false, readOnly: false, error: "", send: vi.fn(async () => true), edit: vi.fn(),
    setError: vi.fn(), local: false,
  });
  status = vi.fn(async () => json(binding));
  read = vi.fn(async () => json(documentData));
  media = vi.fn(async () => ({ ok: true, status: 200, blob: async () => new Blob(["image"], { type: "image/png" }) }));
  vi.stubGlobal("fetch", vi.fn(async (path, options) => {
    if (path === base) return status(options);
    if (path === base + "/read") return read(options);
    if (path === base + "/media") return media(options);
    return json([]);
  }));
});

afterEach(() => {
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
