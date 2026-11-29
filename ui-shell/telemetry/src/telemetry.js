// The UI shell's browser telemetry (core's telemetry.browser): web vitals,
// page loads and script errors of every page as OTLP log records, and for a
// sampled share of page loads their spans, the page load and each call to
// this origin, which carry traceparent so core and the plugin continue the
// trace. Everything goes to core, same origin; core decides what leaves.
// Built into ../web/telemetry.js by build.mjs.

import { context, propagation, trace } from "@opentelemetry/api";
import { W3CTraceContextPropagator } from "@opentelemetry/core";
import { resourceFromAttributes } from "@opentelemetry/resources";
import { BatchSpanProcessor, StackContextManager, TracerProvider } from "@opentelemetry/sdk-trace";
import { OTLPTraceExporter } from "@opentelemetry/exporter-trace-otlp-http";
import { registerInstrumentations } from "@opentelemetry/instrumentation";
import { DocumentLoadInstrumentation } from "@opentelemetry/instrumentation-document-load";
import { FetchInstrumentation } from "@opentelemetry/instrumentation-fetch";
import { onCLS, onFCP, onINP, onLCP, onTTFB } from "web-vitals";

// Pending log records, sent at most every FLUSH_MS, when the page is
// hidden, and when MAX_PENDING wait.
const FLUSH_MS = 5000;
const MAX_PENDING = 50;
// At most this many errors a page load reports: a loop that throws must not
// flood core.
const MAX_ERRORS = 20;

let started = false;

/**
 * Starts telemetry for this page, once: settings are /_kigumi/me's
 * telemetry.browser, {endpoint, sampleRatio}.
 */
export function start(settings) {
  if (started || !settings || typeof settings.endpoint !== "string" || !settings.endpoint.startsWith("/")) return;
  started = true;
  const base = location.origin + settings.endpoint.replace(/\/+$/, "");
  const resource = pageResource();
  const ratio = Number(settings.sampleRatio);
  if (ratio > 0 && Math.random() < ratio) startTracing(base, resource);
  startEvents(base, resource);
}

// A random id for this tab, kept while it is open, never the user's.
function sessionID() {
  const make = () => Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, "0")).join("");
  try {
    let id = sessionStorage.getItem("kigumi-telemetry-session");
    if (!/^[0-9a-f]{32}$/.test(id ?? "")) {
      id = make();
      sessionStorage.setItem("kigumi-telemetry-session", id);
    }
    return id;
  } catch {
    return make();
  }
}

function pageResource() {
  const attrs = {
    "session.id": sessionID(),
    "user_agent.original": navigator.userAgent,
    "browser.language": navigator.language,
  };
  const ua = navigator.userAgentData;
  if (ua) {
    attrs["browser.mobile"] = Boolean(ua.mobile);
    if (ua.platform) attrs["browser.platform"] = ua.platform;
  }
  return attrs;
}

// startTracing traces this page load and its calls to this origin; the
// fetch instrumentation sends traceparent to this origin only.
function startTracing(base, attrs) {
  const provider = new TracerProvider({
    resource: resourceFromAttributes(attrs),
    spanProcessors: [new BatchSpanProcessor({ exporter: new OTLPTraceExporter({ url: base + "/traces" }) })],
  });
  context.setGlobalContextManager(new StackContextManager().enable());
  propagation.setGlobalPropagator(new W3CTraceContextPropagator());
  trace.setGlobalTracerProvider(provider);
  registerInstrumentations({
    tracerProvider: provider,
    instrumentations: [
      new DocumentLoadInstrumentation(),
      new FetchInstrumentation({
        ignoreUrls: [new RegExp("^" + base.replace(/[.*+?^${}()|[\]\\]/g, "\\$&") + "/")],
        clearTimingResources: true,
      }),
    ],
  });
  addEventListener("pagehide", () => provider.forceFlush());
}

// startEvents sends web vitals, the page load and script errors as OTLP
// log records.
function startEvents(base, attrs) {
  const url = base + "/logs";
  let pending = [];
  let errors = 0;
  let timer = 0;

  const flush = () => {
    clearTimeout(timer);
    timer = 0;
    if (!pending.length) return;
    const body = JSON.stringify({
      resourceLogs: [{
        resource: { attributes: Object.entries(attrs).map(([k, v]) => ({ key: k, value: anyValue(v) })) },
        scopeLogs: [{ scope: { name: "kigumi-ui-shell" }, logRecords: pending }],
      }],
    });
    pending = [];
    const blob = new Blob([body], { type: "application/json" });
    // sendBeacon survives the page going away; fetch keepalive otherwise.
    if (!(navigator.sendBeacon && navigator.sendBeacon(url, blob))) {
      fetch(url, { method: "POST", body: blob, keepalive: true, credentials: "same-origin" }).catch(() => {});
    }
  };

  const record = (eventName, attributes, body) => {
    const r = {
      timeUnixNano: String(Date.now()) + "000000",
      eventName,
      attributes: Object.entries(attributes).map(([k, v]) => ({ key: k, value: anyValue(v) })),
    };
    if (body) r.body = { stringValue: body };
    // A sampled page's records carry its trace, so an error opens it.
    const sc = trace.getSpan(context.active())?.spanContext();
    if (sc && sc.traceFlags & 1) {
      r.traceId = sc.traceId;
      r.spanId = sc.spanId;
    }
    pending.push(r);
    if (pending.length >= MAX_PENDING) flush();
    else if (!timer) timer = setTimeout(flush, FLUSH_MS);
  };

  record("browser.page_load", {});
  const vital = (m) => record("browser.web_vital", {
    "browser.web_vital.name": m.name,
    "browser.web_vital.value": Number(m.value),
    "browser.web_vital.rating": m.rating,
  });
  onLCP(vital);
  onINP(vital);
  onCLS(vital);
  onFCP(vital);
  onTTFB(vital);

  const error = (kind, err, message) => {
    if (++errors > MAX_ERRORS) return;
    record("browser.error", {
      "browser.error.kind": kind,
      "exception.type": String(err?.name ?? "Error"),
      "exception.message": String(err?.message ?? message ?? ""),
      "exception.stacktrace": String(err?.stack ?? ""),
    }, String(err?.message ?? message ?? kind));
  };
  addEventListener("error", (e) => error("error", e.error, e.message));
  addEventListener("unhandledrejection", (e) => error("rejection", e.reason instanceof Error ? e.reason : null, String(e.reason)));
  addEventListener("visibilitychange", () => { if (document.visibilityState === "hidden") flush(); });
  addEventListener("pagehide", flush);
}

function anyValue(v) {
  if (typeof v === "boolean") return { boolValue: v };
  if (typeof v === "number") return Number.isInteger(v) ? { intValue: String(v) } : { doubleValue: v };
  return { stringValue: String(v) };
}
