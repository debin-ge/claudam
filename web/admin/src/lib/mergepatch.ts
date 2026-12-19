// The JSON Merge Patch (RFC 7396) that turns one JSON object into another,
// for editing HostConfig.spec as a whole (11 §6, third tier): only what
// changed is sent, so the request reads as the change and the control
// plane checks it against the generation the edit started from.

export type JSONObject = { [k: string]: unknown };

export const isObject = (v: unknown): v is JSONObject => v !== null && typeof v === "object" && !Array.isArray(v);

/** Structural equality of JSON values: key order does not matter, array order does. */
export function jsonEqual(a: unknown, b: unknown): boolean {
  if (a === b) return true;
  if (Array.isArray(a) || Array.isArray(b)) {
    if (!Array.isArray(a) || !Array.isArray(b) || a.length !== b.length) return false;
    return a.every((v, i) => jsonEqual(v, b[i]));
  }
  if (isObject(a) && isObject(b)) {
    const ka = Object.keys(a);
    if (ka.length !== Object.keys(b).length) return false;
    return ka.every((k) => Object.hasOwn(b, k) && jsonEqual(a[k], b[k]));
  }
  return false;
}

export interface PatchDiff {
  /** Applied to `from` by RFC 7396, gives `to`. */
  patch: JSONObject;
  /** The changed fields, dotted ("firewall.extraRules"): an array counts as one field. */
  paths: string[];
}

/**
 * The merge patch from `from` to `to`. A field gone is null; an object is
 * gone into field by field; anything else (arrays included) is sent whole
 * when it differs. A null inside a new object would mean "remove" to the
 * receiver: HostConfig has no null fields, and the control plane's strict
 * check refuses what does not fit.
 */
export function mergePatch(from: JSONObject, to: JSONObject, prefix = ""): PatchDiff {
  const patch: JSONObject = {};
  const paths: string[] = [];
  for (const k of Object.keys(from)) {
    if (!Object.hasOwn(to, k)) {
      patch[k] = null;
      paths.push(prefix + k);
    }
  }
  for (const [k, v] of Object.entries(to)) {
    const had = Object.hasOwn(from, k);
    const old = from[k];
    if (isObject(old) && isObject(v)) {
      const sub = mergePatch(old, v, `${prefix}${k}.`);
      if (sub.paths.length > 0) {
        patch[k] = sub.patch;
        paths.push(...sub.paths);
      }
    } else if (v === null) {
      // null removes: a change only when there was something to remove.
      if (had) {
        patch[k] = null;
        paths.push(prefix + k);
      }
    } else if (!had || !jsonEqual(old, v)) {
      patch[k] = v;
      paths.push(prefix + k);
    }
  }
  return { patch, paths };
}

/** RFC 7396 applied, for checking mergePatch against its definition. */
export function applyMergePatch(target: unknown, patch: unknown): unknown {
  if (!isObject(patch)) return patch;
  const out: JSONObject = isObject(target) ? { ...target } : {};
  for (const [k, v] of Object.entries(patch)) {
    if (v === null) delete out[k];
    else out[k] = applyMergePatch(out[k], v);
  }
  return out;
}
