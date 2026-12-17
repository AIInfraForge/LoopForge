// Detection is intentionally broader than the allowlist. An unsupported link
// must stay out of the shared transcript, drafts and the generation queue too.
export function hasFeishuLink(text) {
  return /\bfeishu\.cn(?:[/:?#]|$|\s)/i.test(text);
}

export function feishuDocumentURL(text) {
  if ((text.match(/\bfeishu\.cn\b/gi) || []).length !== 1) return null;
  const [raw] = text.match(/https:\/\/(?:[a-z\d-]+\.)?feishu\.cn\/[^\s<>"'`，。、；：！？（）【】「」]+/i) || [];
  if (!raw) return null;
  // Validate the literal path before constructing a URL: browsers normalize
  // dot segments. Do not silently drop a sheet or range when parsing a paste.
  const url = raw.replace(/[)\]},;.。]+$/, "");
  if (!/^https:\/\/(?:[a-z\d-]+\.)?feishu\.cn\/(docx|wiki|sheets)\/[\w-]{1,128}\/?(?:[?#]|$)/i.test(url)) return null;
  const { searchParams, hash } = new URL(url);
  if (hash && !/^#[\w-]+$/.test(hash)) return null;
  for (const [key, value] of searchParams) {
    if (!["from", "source", "fromScene", "share_token", "sheet", "range"].includes(key) ||
        searchParams.getAll(key).length !== 1 || !/^[\w:-]{1,128}$/.test(value)) return null;
  }
  return url;
}
