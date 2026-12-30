// Normalize only for the request. Keep the original text editable in the field.
export function readKey(text: string) {
  return text
    .slice(text.lastIndexOf("#") + 1)
    .trim()
    .replace(/^pk_/i, "")
    .replace(/[\s-]/g, "")
    .toUpperCase();
}

export function ready(key: string) {
  return key.length === 32 && /^[A-Z2-7]+$/.test(key);
}
