"use client";
import { useEffect, useRef, useState } from 'react';
import type { HubCall } from '../lib/hub-types';
import { useI18n } from '../lib/i18n';

const readInterval = 10_000;

export default function HubStats({ call, active, refreshKey }: { call: HubCall; active: boolean; refreshKey: string }) {
  const [stats, setStats] = useState<{ today: number; total: number } | null>(null);
  const [error, setError] = useState('');
  const visible = useRef(false);
  const lastRead = useRef<number | null>(null);
  const schedule = useRef<() => void>(() => {});
  const { t: tr } = useI18n();

  useEffect(() => {
    let disposed = false;
    let pending: AbortController | undefined;
    let timer: ReturnType<typeof setTimeout> | undefined;

    const readWhenDue = () => {
      clearTimeout(timer);
      if (disposed || !visible.current || document.hidden) {
        pending?.abort();
        pending = undefined;
        return;
      }
      if (pending) return;
      const now = Date.now();
      const wait = lastRead.current === null ? 0 : lastRead.current + readInterval - now;
      if (wait > 0) {
        timer = setTimeout(readWhenDue, wait);
        return;
      }
      const controller = new AbortController();
      pending = controller;
      lastRead.current = now;
      void call<{ today: number; total: number }>('stats', {}, undefined, { signal: controller.signal })
        .then(value => {
          if (controller.signal.aborted) return;
          setStats(value);
          setError('');
        })
        .catch(e => {
          if (!controller.signal.aborted) setError(e instanceof Error ? e.message : '读取当前工作区的统计中断，请稍后重试；原统计仍保留。');
        })
        .finally(() => {
          if (pending !== controller) return;
          pending = undefined;
          readWhenDue();
        });
    };

    schedule.current = readWhenDue;
    readWhenDue();
    document.addEventListener('visibilitychange', readWhenDue);
    return () => {
      disposed = true;
      readWhenDue();
      document.removeEventListener('visibilitychange', readWhenDue);
    };
  }, [call]);

  useEffect(() => {
    visible.current = active;
    schedule.current();
  }, [active, refreshKey]);

  return <div className="hub-note" aria-live="polite">
    <strong>{tr('今日检测')} {stats?.today ?? '—'} · {tr('累计检测')} {stats?.total ?? '—'}</strong>
    <p className="muted">{tr('显示当前工作区已受理的检测报告份数；补测和重复提交不会另算一份，单问单答不计入。')}</p>
    {error && <p role="status">{tr(error)}</p>}
  </div>;
}
