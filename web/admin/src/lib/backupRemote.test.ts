// What the backup upload's form checks before sending (03 §4.2), the same
// rules as claudam-control's (internal/control/backup/remote.go).
import { describe, expect, it } from "vitest";
import { checkRemote, emptyRemote, endpointProblem, firstRemoteProblem, fromRemote, isPlainHTTP, remoteBody, type RemoteFields } from "./backupRemote";

const good: RemoteFields = { ...emptyRemote, endpoint: "https://s3.example.com", bucket: "claudam-backups", accessKeyId: "AKIAIOSFODNN7EXAMPLE" };

describe("isPlainHTTP", () => {
  it("tells an http:// address from an https:// one", () => {
    expect(isPlainHTTP("http://minio.example.com:9000")).toBe(true);
    expect(isPlainHTTP("HTTP://minio.example.com")).toBe(true);
    expect(isPlainHTTP("https://minio.example.com")).toBe(false);
    expect(isPlainHTTP("")).toBe(false);
  });
});

describe("endpointProblem", () => {
  it("takes https:// or http://host[:port] with at most a trailing slash", () => {
    for (const ok of [
      "https://s3.example.com",
      "https://s3.example.com/",
      "https://minio.example.com:9000",
      "HTTPS://s3.example.com",
      "https://[2001:db8::1]:9000",
      "https://192.0.2.10",
      "http://minio.example.com:9000",
      "http://192.0.2.10:9000/",
      "HTTP://s3.example.com",
    ])
      expect(endpointProblem(ok), ok).toBeNull();
  });

  it("refuses another scheme, a path, a query, a fragment, user info, spaces and no host", () => {
    for (const bad of [
      "ftp://s3.example.com",
      "s3://claudam-backups",
      "s3.example.com",
      "http:s3.example.com",
      "http://s3.example.com/bucket",
      "http://key@example.com",
      "https:s3.example.com",
      "https:/s3.example.com",
      "https://",
      "https:///",
      "https://s3.example.com/bucket",
      "https://s3.example.com//",
      "https://s3.example.com?x",
      "https://s3.example.com#x",
      "https://key@example.com",
      "https://key:secret@example.com",
      " https://s3.example.com",
      "https://s3.example.com ",
      "https://s3 .example.com",
      "https:\\\\s3.example.com",
    ])
      expect(endpointProblem(bad), bad).not.toBeNull();
  });
});

describe("checkRemote", () => {
  it("passes a good first configuration with a secret, and a change without one", () => {
    expect(checkRemote(good, "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", true)).toEqual({});
    expect(checkRemote(good, "", false)).toEqual({});
  });

  it("wants the secret the first time, and printable without spaces when given", () => {
    expect(checkRemote(good, "", true).secretAccessKey).toContain("第一次配置要填");
    expect(checkRemote(good, "has space", false).secretAccessKey).toBeDefined();
    expect(checkRemote(good, "x".repeat(257), false).secretAccessKey).toBeDefined();
  });

  it("takes an empty prefix or segments ending in /", () => {
    for (const ok of ["", "claudam/", "a/b/", "x.y_z-(1)/"]) expect(checkRemote({ ...good, prefix: ok }, "", false).prefix, ok).toBeUndefined();
    for (const bad of ["claudam", "/claudam/", "a//", "../", "a/../", "with space/", "中文/", `${"a".repeat(200)}/`])
      expect(checkRemote({ ...good, prefix: bad }, "", false).prefix, bad).toBeDefined();
  });

  it("wants the region, bucket and access key id", () => {
    const p = checkRemote({ ...good, region: "", bucket: "", accessKeyId: "" }, "", false);
    expect(Object.keys(p).sort()).toEqual(["accessKeyId", "bucket", "region"]);
    expect(checkRemote({ ...good, region: "US-East-1" }, "", false).region).toBeDefined();
    expect(checkRemote({ ...good, accessKeyId: "a b" }, "", false).accessKeyId).toBeDefined();
  });

  it("names the first problem in the order of the form", () => {
    expect(firstRemoteProblem(checkRemote({ ...good, endpoint: "", bucket: "" }, "", true))).toBe("地址要填");
    expect(firstRemoteProblem({})).toBeNull();
  });
});

describe("remoteBody", () => {
  it("sends the secret only when typed", () => {
    expect(remoteBody(good, "")).toEqual(good);
    expect(remoteBody(good, "s")).toEqual({ ...good, secretAccessKey: "s" });
  });

  it("prefills a change from the stored configuration", () => {
    expect(fromRemote({ endpoint: "https://s3.example.com", region: "eu-west-1", bucket: "b", prefix: "", pathStyle: true, accessKeyId: "k", secretSet: true })).toEqual({
      endpoint: "https://s3.example.com",
      region: "eu-west-1",
      bucket: "b",
      prefix: "",
      pathStyle: true,
      accessKeyId: "k",
    });
  });
});
