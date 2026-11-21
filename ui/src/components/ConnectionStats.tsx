import { useEffect, useState, type ReactNode } from "react";
import { useInterval } from "usehooks-ts";
import {useReactAt} from 'i18n-auto-extractor/react'
import { isMobile } from "react-device-detect";
import { ChevronRightIcon } from "@heroicons/react/20/solid";

import { GridCard } from "@components/Card";
import { useRTCStore, useUiStore } from "@/hooks/stores";
import StatChart from "@components/StatChart";
import Sparkline from "@components/Sparkline";
import { useSystemStatsSampler, useSystemStatsStore, type SystemStatsSample } from "@/hooks/useSystemStats";
import { cx } from "@/cva.config";

function createChartArray<T, K extends keyof T>(
  stream: Map<number, T>,
  metric: K,
): { date: number; stat: T[K] | null }[] {
  const now = Math.floor(Date.now() / 1000);
  const historySeconds = 120;

  // A paused sampler can retain old entries; never expand gaps beyond this window.
  return Array.from({ length: historySeconds }, (_, i) => {
    const currentDate = now - historySeconds + 1 + i;
    return {
      date: currentDate,
      stat: stream.get(currentDate)?.[metric] ?? null,
    };
  });
}

function sortedEntries<T>(stream: Map<number, T>): [number, T][] {
  return Array.from(stream.entries()).sort((a, b) => a[0] - b[0]);
}

// Numeric series for a metric, chronologically ordered, with an optional scale
// factor (WebRTC reports RTT and jitter in seconds, the panel shows ms).
function numericSeries<T, K extends keyof T>(
  stream: Map<number, T>,
  metric: K,
  scale = 1,
): number[] {
  const series: number[] = [];
  for (const [, stat] of sortedEntries(stream)) {
    const value = stat[metric] as unknown;
    if (typeof value === "number" && Number.isFinite(value)) {
      series.push(value * scale);
    }
  }
  return series;
}

type OpenGroups = { system: boolean; connection: boolean };

const OPEN_GROUPS_STORAGE_KEY = "connectionStatsOpenGroups";

// Both groups start collapsed; a cached choice wins so a reload restores the
// view the user left behind.
function loadOpenGroups(): OpenGroups {
  const collapsed: OpenGroups = { system: false, connection: false };
  try {
    const raw = localStorage.getItem(OPEN_GROUPS_STORAGE_KEY);
    if (!raw) return collapsed;
    const parsed = JSON.parse(raw) as Partial<OpenGroups>;
    return {
      system: parsed.system === true,
      connection: parsed.connection === true,
    };
  } catch {
    return collapsed;
  }
}

interface StatsRow {
  id: string;
  /** Untranslated English label, mapped through $at(). */
  title: string;
  unit: string;
  precision: number;
  domain: [number, number];
  series: number[];
  current: number | null;
  /** Full two-minute series, built lazily because it is only needed when expanded. */
  chart: () => { date: number; stat: number | null }[];
  supported?: boolean;
}

function formatValue(row: StatsRow): string {
  if (row.current === null) return "—";
  return `${row.current.toFixed(row.precision)}${row.unit}`;
}

function StatsRowItem({
  row,
  open,
  onToggle,
}: {
  row: StatsRow;
  open: boolean;
  onToggle: () => void;
}) {
  const { $at } = useReactAt();
  return (
    <div className="border-b border-slate-800/10 last:border-b-0 dark:border-slate-300/10">
      <button
        type="button"
        onClick={onToggle}
        className="flex w-full items-center gap-2 px-3 py-1.5 text-left hover:bg-slate-500/5"
      >
        <ChevronRightIcon
          className={cx(
            "size-3.5 shrink-0 text-slate-500 transition-transform",
            open && "rotate-90",
          )}
        />
        <span className="min-w-0 flex-1 truncate text-xs text-slate-700 dark:text-slate-200">
          {$at(row.title)}
        </span>
        <span className="shrink-0 text-right text-xs font-medium tabular-nums text-slate-900 dark:text-slate-100">
          {formatValue(row)}
        </span>
        <Sparkline values={row.series} className="ml-1" />
      </button>
      {open && (
        <div className="flex h-[120px] w-full items-center justify-center px-1 pb-2 text-sm text-slate-500">
          {row.supported === false ? (
            <p className="text-black dark:text-white">{$at("Metric not supported")}</p>
          ) : row.series.length === 0 ? (
            <p className="text-slate-700 dark:text-slate-300">Waiting for data...</p>
          ) : (
            <StatChart
              data={row.chart().map(point => ({
                date: point.date,
                stat:
                  point.stat === null || point.stat === undefined
                    ? null
                    : Number(Number(point.stat).toFixed(row.precision)),
              }))}
              domain={row.domain}
              unit={row.unit}
            />
          )}
        </div>
      )}
    </div>
  );
}

function StatsGroup({
  title,
  open,
  onToggle,
  children,
}: {
  title: string;
  open: boolean;
  onToggle: () => void;
  children: ReactNode;
}) {
  const { $at } = useReactAt();
  return (
    <section className="space-y-2">
      <button
        type="button"
        onClick={onToggle}
        className="flex w-full items-center gap-2 text-left"
      >
        <ChevronRightIcon
          className={cx(
            "size-5 shrink-0 text-slate-600 transition-transform dark:text-slate-300",
            open && "rotate-90",
          )}
        />
        <h2 className="text-lg font-semibold text-black dark:text-white">{$at(title)}</h2>
      </button>
      {open && <GridCard>{children}</GridCard>}
    </section>
  );
}

export default function ConnectionStatsSidebar() {
  const inboundRtpStats = useRTCStore(state => state.inboundRtpStats);
  const candidatePairStats = useRTCStore(state => state.candidatePairStats);

  function isMetricSupported<T, K extends keyof T>(
    stream: Map<number, T>,
    metric: K,
  ): boolean {
    return Array.from(stream).some(([, stat]) => stat[metric] !== undefined);
  }

  const appendInboundRtpStats = useRTCStore(state => state.appendInboundRtpStats);
  const appendIceCandidatePair = useRTCStore(state => state.appendCandidatePairStats);
  const appendDiskDataChannelStats = useRTCStore(
    state => state.appendDiskDataChannelStats,
  );
  const appendLocalCandidateStats = useRTCStore(state => state.appendLocalCandidateStats);
  const appendRemoteCandidateStats = useRTCStore(
    state => state.appendRemoteCandidateStats,
  );

  const peerConnection = useRTCStore(state => state.peerConnection);
  const mediaStream = useRTCStore(state => state.mediaStream);
  const sidebarView = useUiStore(state => state.sidebarView);
  const systemSamples = useSystemStatsStore(state => state.samples);
  const { $at }= useReactAt();

  const [openGroups, setOpenGroups] = useState<OpenGroups>(loadOpenGroups);
  const [openRows, setOpenRows] = useState<Record<string, boolean>>({});

  // Remember which group the user left open so a reload restores the same view.
  useEffect(() => {
    try {
      localStorage.setItem(OPEN_GROUPS_STORAGE_KEY, JSON.stringify(openGroups));
    } catch {
      // Private mode or a full quota: keeping the panel usable matters more.
    }
  }, [openGroups]);

  const toggleGroup = (group: keyof OpenGroups) =>
    setOpenGroups(prev => ({ ...prev, [group]: !prev[group] }));
  const toggleRow = (id: string) =>
    setOpenRows(prev => ({ ...prev, [id]: !prev[id] }));

  useSystemStatsSampler(sidebarView === "connection-stats");

  useInterval(function collectWebRTCStats() {
    (async () => {
      if (!mediaStream) return;
      const videoTrack = mediaStream.getVideoTracks()[0];
      if (!videoTrack) return;
      const stats = await peerConnection?.getStats();
      let successfulLocalCandidateId: string | null = null;
      let successfulRemoteCandidateId: string | null = null;

      stats?.forEach(report => {
        if (report.type === "inbound-rtp") {
          appendInboundRtpStats(report);
        } else if (report.type === "candidate-pair" && report.nominated) {
          if (report.state === "succeeded") {
            successfulLocalCandidateId = report.localCandidateId;
            successfulRemoteCandidateId = report.remoteCandidateId;
          }

          appendIceCandidatePair(report);
        } else if (report.type === "local-candidate") {
          // We only want to append the local candidate stats that were used in nominated candidate pair
          if (successfulLocalCandidateId === report.id) {
            appendLocalCandidateStats(report);
          }
        } else if (report.type === "remote-candidate") {
          if (successfulRemoteCandidateId === report.id) {
            appendRemoteCandidateStats(report);
          }
        } else if (report.type === "data-channel" && report.label === "disk") {
          appendDiskDataChannelStats(report);
        }
      });
    })();
  }, 500);

  // Device monitor rows, matching what the on-device screen shows.
  const systemMetrics: Array<{
    key: keyof SystemStatsSample;
    title: string;
    unit: string;
    precision: number;
    domain: [number, number];
  }> = [
    {
      key: "cpu_usage",
      title: "CPU Usage",
      unit: " %",
      precision: 0,
      domain: [0, 100],
    },
    {
      key: "mem_usage",
      title: "Memory Usage",
      unit: " %",
      precision: 0,
      domain: [0, 100],
    },
    {
      key: "cpu_temp",
      title: "CPU Temperature",
      unit: " °C",
      precision: 0,
      domain: [0, 100],
    },
    {
      key: "down_mbps",
      title: "Network Downlink",
      unit: " Mb/s",
      precision: 1,
      domain: [0, 100],
    },
    {
      key: "up_mbps",
      title: "Network Uplink",
      unit: " Mb/s",
      precision: 1,
      domain: [0, 100],
    },
  ];

  const systemRows: StatsRow[] = systemMetrics.map(metric => {
    const series = numericSeries(systemSamples, metric.key);
    return {
      id: `system-${metric.key}`,
      title: metric.title,
      unit: metric.unit,
      precision: metric.precision,
      domain: metric.domain,
      series,
      current: series.length > 0 ? series[series.length - 1] : null,
      chart: () =>
        createChartArray(systemSamples, metric.key).map(point => ({
          date: point.date,
          stat:
            point.stat === null || point.stat === undefined
              ? null
              : Number(point.stat),
        })),
    };
  });

  // WebRTC rows. RTT and jitter arrive in seconds and are shown in ms.
  const connectionMetrics: Array<{
    id: string;
    title: string;
    unit: string;
    precision: number;
    domain: [number, number];
    series: number[];
    chart: () => { date: number; stat: number | null }[];
    supported: boolean;
  }> = [
    {
      id: "packetsLost",
      title: "Packet Loss",
      unit: " pkt",
      precision: 0,
      domain: [0, 100],
      series: numericSeries(inboundRtpStats, "packetsLost"),
      chart: () =>
        createChartArray(inboundRtpStats, "packetsLost").map(point => ({
          date: point.date,
          stat: point.stat ?? null,
        })),
      supported: isMetricSupported(inboundRtpStats, "packetsLost"),
    },
    {
      id: "rtt",
      title: "Round Trip Time",
      unit: " ms",
      precision: 1,
      domain: [0, 600],
      series: numericSeries(candidatePairStats, "currentRoundTripTime", 1000),
      chart: () =>
        createChartArray(candidatePairStats, "currentRoundTripTime").map(point => ({
          date: point.date,
          stat:
            point.stat === null || point.stat === undefined
              ? null
              : Math.round(point.stat * 1000),
        })),
      supported: isMetricSupported(candidatePairStats, "currentRoundTripTime"),
    },
    {
      id: "jitter",
      title: "Jitter",
      unit: " ms",
      precision: 1,
      domain: [0, 300],
      series: numericSeries(inboundRtpStats, "jitter", 1000),
      chart: () =>
        createChartArray(inboundRtpStats, "jitter").map(point => ({
          date: point.date,
          stat:
            point.stat === null || point.stat === undefined
              ? null
              : Math.round(point.stat * 1000),
        })),
      supported: isMetricSupported(inboundRtpStats, "jitter"),
    },
    {
      id: "fps",
      title: "Frame per second",
      unit: " fps",
      precision: 0,
      domain: [0, 80],
      series: numericSeries(inboundRtpStats, "framesPerSecond"),
      chart: () =>
        createChartArray(inboundRtpStats, "framesPerSecond").map(point => ({
          date: point.date,
          stat: point.stat ?? null,
        })),
      supported: isMetricSupported(inboundRtpStats, "framesPerSecond"),
    },
  ];

  const connectionRows: StatsRow[] = connectionMetrics.map(metric => ({
    id: `connection-${metric.id}`,
    title: metric.title,
    unit: metric.unit,
    precision: metric.precision,
    domain: metric.domain,
    series: metric.series,
    current: metric.series.length > 0 ? metric.series[metric.series.length - 1] : null,
    chart: metric.chart,
    supported: metric.supported,
  }));

  return (
    <div className="grid h-full grid-rows-(--grid-headerBody) shadow-xs">
      {/*<SidebarHeader title={$at("Connection Stats")} setSidebarView={setSidebarView} />*/}
      <div className="h-full space-y-4  px-0 py-2 pb-8">
        <div className="space-y-4">
          {/*
            The entire sidebar component is always rendered, with a display none when not visible
            The charts below, need a height and width, otherwise they throw. So simply don't render them unless the thing is visible
          */}
          {sidebarView === "connection-stats" && (
            <div className="space-y-4 px-0.5">
              <StatsGroup
                title="System Stats"
                open={openGroups.system}
                onToggle={() => toggleGroup("system")}
              >
                {systemRows.map(row => (
                  <StatsRowItem
                    key={row.id}
                    row={row}
                    open={!!openRows[row.id]}
                    onToggle={() => toggleRow(row.id)}
                  />
                ))}
              </StatsGroup>

              <StatsGroup
                title="Connection Stats"
                open={openGroups.connection}
                onToggle={() => toggleGroup("connection")}
              >
                {connectionRows.map(row => (
                  <StatsRowItem
                    key={row.id}
                    row={row}
                    open={!!openRows[row.id]}
                    onToggle={() => toggleRow(row.id)}
                  />
                ))}
              </StatsGroup>
            </div>
          )}
        </div>
        {isMobile&&<div className="h-[30px]"></div>}
      </div>
    </div>
  );
}
