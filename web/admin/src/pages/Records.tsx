// The two record pages split off the system page (11 §5, the owner's
// decision of 2026-12-20): the audit log and the backup records, next to
// the events under 记录.
import { PageHeader, Section } from "../components/status";
import { AuditLog, BackupRecords } from "./SystemLists";

export function AuditPage() {
  return (
    <>
      <PageHeader title="审计日志" description="谁在什么时候改了什么：时间、会话或管理令牌、来源、请求、对象、结果、正文的摘要，新的在上。" />
      <Section title="审计日志" description="只记改动，以及看 root 密码、登录私钥、验证器二维码这几次读">
        <AuditLog />
      </Section>
    </>
  );
}

export function BackupsPage() {
  return (
    <>
      <PageHeader title="备份记录" description="控制面数据库的每一份备份和它的上传结果，新的在上。立即备份和上传的配置在系统页。" />
      <Section title="备份记录" description="每一份备份和它的上传结果（09 第 8 节）">
        <BackupRecords />
      </Section>
    </>
  );
}
