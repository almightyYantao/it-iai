import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { api, ApiError } from "../lib/api";
import { timeAgo } from "../lib/format";
import type { IdleSettings } from "../lib/types";
import { Alert, Badge, Button, Card, CardBody, CardHeader, Input, Switch, confirmDialog } from "./ui";

const fail = (e: unknown) => toast.error(e instanceof ApiError ? e.message : String(e));
const day = (iso?: string | null) => (iso ? new Date(iso).toLocaleString("zh-CN", { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" }) : "—");

function useIdleActions(slug: string) {
  const qc = useQueryClient();
  const refresh = () => {
    qc.invalidateQueries({ queryKey: ["idle", slug] });
    qc.invalidateQueries({ queryKey: ["project", slug] });
  };
  const wake = useMutation({ mutationFn: () => api.wakeProject(slug), onSuccess: () => { toast.success("正在唤醒，大约一分钟后可以访问"); refresh(); }, onError: fail });
  const sleep = useMutation({ mutationFn: () => api.sleepProject(slug), onSuccess: () => { toast.success("已休眠"); refresh(); }, onError: fail });
  const exempt = useMutation({ mutationFn: (v: boolean) => api.putProjectIdle(slug, v), onSuccess: () => { toast.success("已保存"); refresh(); }, onError: fail });
  return { wake, sleep, exempt };
}

// Banner at the top of a sleeping project's page: why the URL doesn't answer
// and the one button that fixes it.
export function SleepingBanner({ slug }: { slug: string }) {
  const q = useQuery({ queryKey: ["idle", slug], queryFn: () => api.projectIdle(slug) });
  const { wake } = useIdleActions(slug);
  return (
    <Alert variant="warning" className="mb-6"
      action={<Button disabled={wake.isPending} onClick={() => wake.mutate()}>唤醒</Button>}>
      <b>项目已休眠</b> · {q.data?.slept_at ? `${timeAgo(q.data.slept_at)}因 ${q.data.days} 天无人使用被缩容到 0，` : "已缩容到 0，"}
      数据和配置都保留着。唤醒或重新部署后大约一分钟可以访问。
    </Alert>
  );
}

// Per-project idle status: when it was last used, when it would sleep, and
// the admin-only "keep running" switch for workers without HTTP traffic.
export function ProjectIdlePanel({ slug, status }: { slug: string; status: string }) {
  const q = useQuery({ queryKey: ["idle", slug], queryFn: () => api.projectIdle(slug), refetchInterval: 60000 });
  const { sleep, exempt } = useIdleActions(slug);
  const d = q.data;
  if (!d) return null;
  const awake = status === "running" || status === "stopped" || status === "error";
  let plan: React.ReactNode;
  if (status === "sleeping") plan = <Badge>已休眠</Badge>;
  else if (d.exempt) plan = <Badge variant="success">常驻，不会自动休眠</Badge>;
  else if (!d.enabled) plan = <span className="text-ink-muted">平台未开启自动休眠</span>;
  else if (!d.tracking) plan = <span className="text-ink-muted">访问统计尚未开始</span>;
  else plan = <span>预计 <b className="tabular-nums">{day(d.sleeps_at)}</b> 休眠（之前有访问或部署会顺延）</span>;
  return (
    <Card>
      <CardHeader title="自动休眠" description={`${d.days} 天没有访问、部署或出站请求的项目会缩容到 0，释放占用的资源；提前 ${d.warn_days} 天私信提醒负责人。数据和配置都保留。`} />
      <CardBody className="space-y-3 text-[13px]">
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div><div className="text-[12px] text-ink-faint">最近活跃</div><div className="tabular-nums">{day(d.last_activity)}（{timeAgo(d.last_activity)}）</div></div>
          <div><div className="text-[12px] text-ink-faint">休眠计划</div><div>{plan}</div></div>
        </div>
        {(d.can_admin || (d.can_manage && awake)) && (
          <div className="flex flex-wrap items-center gap-4 border-t border-line pt-3">
            {d.can_admin && (
              <label className="flex items-center gap-2">
                <Switch checked={d.exempt} disabled={exempt.isPending} onCheckedChange={(v) => exempt.mutate(v)} />
                <span>常驻（后台任务等没有网页访问的项目）</span>
              </label>
            )}
            {d.can_manage && awake && (
              <Button variant="secondary" className="ml-auto" disabled={sleep.isPending}
                onClick={async () => (await confirmDialog({ title: "现在休眠这个项目？", description: "项目会缩容到 0，网址暂时无法访问。之后可以在本页唤醒，或重新部署。" })) && sleep.mutate()}>
                立即休眠
              </Button>
            )}
          </div>
        )}
      </CardBody>
    </Card>
  );
}

// Platform policy, on the ops page.
export function IdleDefaults() {
  const q = useQuery({ queryKey: ["idle-settings"], queryFn: api.idleSettings });
  const [v, setV] = useState<Pick<IdleSettings, "enabled" | "days" | "warn_days"> | null>(null);
  const cur = v ?? (q.data ? { enabled: q.data.enabled, days: q.data.days, warn_days: q.data.warn_days } : null);
  const save = useMutation({ mutationFn: () => api.putIdleSettings(cur!), onSuccess: () => { toast.success("已保存"); setV(null); q.refetch(); }, onError: fail });
  if (!cur) return null;
  return (
    <Card>
      <CardHeader title="闲置项目自动休眠"
        description="按 Traefik 的访问计数、部署和出站请求判断项目是否有人用。闲置到期前私信负责人，到期后把项目缩容到 0（数据、配置保留），负责人在项目页一键唤醒，重新部署也会自动恢复。没有网页访问的后台任务，在项目页设为常驻。" />
      <CardBody className="max-w-xl space-y-4">
        <label className="flex items-center gap-3"><Switch checked={cur.enabled} onCheckedChange={(b) => setV({ ...cur, enabled: b })} /><span>启用自动休眠</span></label>
        <div className="grid grid-cols-2 gap-3">
          <label className="block"><span className="mb-1 block text-[12.5px] font-medium">闲置多少天后休眠</span>
            <Input type="number" min={1} max={365} value={cur.days} onChange={(e) => setV({ ...cur, days: Number(e.target.value) })} /></label>
          <label className="block"><span className="mb-1 block text-[12.5px] font-medium">提前几天提醒（0 = 不提醒）</span>
            <Input type="number" min={0} value={cur.warn_days} onChange={(e) => setV({ ...cur, warn_days: Number(e.target.value) })} /></label>
        </div>
        {q.data?.tracking_since
          ? <p className="text-[12px] text-ink-faint">访问统计从 {day(q.data.tracking_since)} 开始；在此之前没有访问记录，最早要到统计满 {cur.days} 天后才会有项目休眠。</p>
          : <Alert variant="warning">还没有抓到 Traefik 的访问计数，暂不会休眠任何项目。</Alert>}
        <p className="text-[12px] text-ink-faint">提醒和休眠通知通过「告警通知」里的 Bot Token 私信负责人；没配 Bot Token 时只发到告警频道。</p>
        <div className="flex justify-end"><Button disabled={save.isPending} onClick={() => save.mutate()}>保存</Button></div>
      </CardBody>
    </Card>
  );
}
