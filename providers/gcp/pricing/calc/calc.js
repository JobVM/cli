// Price calculator logic of docs/prices-calculator.html. The generator
// (controller/cmd/genprices) puts this file and the price data into the
// page. calc_test.js and the Go test TestCalculatorJS check it.
"use strict";
const Calc = (() => {
  // Cloud Run limits. Read (docs/research/serverless-vs-spot-arm.md):
  // at most 8 vCPU and 32 GiB; below 1 vCPU only on gen1, with at most
  // 1 GiB. NOT VERIFIED (from memory): the CPU values 1, 2, 4, 6, 8, at
  // most 4 GiB per vCPU, and the minimum memory of 4, 6 and 8 vCPU.
  const RUN_CPUS = [0.5, 1, 2, 4, 6, 8];
  const RUN_GB_PER_CPU = 4;
  const RUN_MIN_GB = { 0.5: 0.5, 1: 0.5, 2: 0.5, 4: 2, 6: 4, 8: 4 };

  // predefined returns the predefined type of family f for the shape, or null.
  function predefined(name, f, cpu, gb) {
    if (!f.cpus.includes(cpu)) return null;
    for (const [shape, ratio] of Object.entries(f.ratios)) {
      if (Math.abs(cpu * ratio - gb) < 1e-9) return `${name}-${shape}-${cpu}`;
    }
    return null;
  }

  // customOK tells if a custom type of family f can have the shape. ext is
  // true when the region has an extended memory price for the family.
  function customOK(f, cpu, gb, ext) {
    if (!f.custom || !f.customCpus.includes(cpu)) return false;
    if (Math.abs(gb * 4 - Math.round(gb * 4)) > 1e-9) return false; // 256 MB steps
    if (gb < f.gbMin * cpu - 1e-9) return false;
    if (gb > f.gbMax * cpu + 1e-9 && !ext) return false;
    return true;
  }

  // vmHour returns {type, custom, onDemand, spot} per hour for the shape of
  // family name in region r, or null when the family cannot have it. A
  // spot value of 0 means no spot price.
  function vmHour(data, region, name, cpu, gb) {
    const f = data.families[name];
    const r = data.regions[region];
    if (!f || !r || !r.rates[name]) return null;
    const t = predefined(name, f, cpu, gb);
    if (t) {
      const [c, g, sc, sg] = r.rates[name];
      return { type: t, custom: false, onDemand: c * cpu + g * gb, spot: sc > 0 ? sc * cpu + sg * gb : 0 };
    }
    const cr = r.custom[name];
    if (!cr) return null;
    const [c, g, e, sc, sg, se] = cr;
    if (!customOK(f, cpu, gb, e > 0)) return null;
    const lim = f.gbMax * cpu;
    const base = Math.min(gb, lim);
    const ext = Math.max(0, gb - lim);
    let spot = 0;
    if (sc > 0 && sg > 0 && (ext === 0 || se > 0)) spot = sc * cpu + sg * base + se * ext;
    return {
      type: `${name}-custom-${cpu}-${Math.round(gb * 1024)}`, custom: true,
      onDemand: c * cpu + g * base + e * ext, spot,
    };
  }

  // diskHour is the price of the boot disk of family name per hour.
  function diskHour(data, region, name) {
    const f = data.families[name];
    const t = f.hyperdisk ? "hyperdisk-balanced" : "pd-balanced";
    const r = data.regions[region];
    const p = (r && r.disk[t]) || data.regions["us-central1"].disk[t] || 0;
    return data.consts.bootDiskGB * p;
  }

  // billedSec is the Compute Engine billed time: per second, at least the
  // minimum, for the start time plus the job.
  function billedSec(data, jobSec, startSec) {
    return Math.max(data.consts.minBillSec, startSec + jobSec);
  }

  // jobCost is the cost of one job: VM and boot disk for the billed time.
  function jobCost(data, vmPerHour, diskPerHour, jobSec, startSec) {
    return ((vmPerHour + diskPerHour) * billedSec(data, jobSec, startSec)) / 3600;
  }

  // closestPredefined returns the cheapest predefined type of the family
  // with at least cpu vCPUs and gb memory: {type, cpu, gb, onDemand, spot}.
  function closestPredefined(data, region, name, cpu, gb, spot) {
    const f = data.families[name];
    let best = null;
    for (const c of f.cpus) {
      for (const ratio of Object.values(f.ratios)) {
        const g = c * ratio;
        if (c < cpu || g < gb - 1e-9) continue;
        const p = vmHour(data, region, name, c, g);
        if (!p) continue;
        const key = spot ? p.spot : p.onDemand;
        if (key <= 0) continue;
        if (!best || key < (spot ? best.spot : best.onDemand)) best = { ...p, cpu: c, gb: g };
      }
    }
    return best;
  }

  // options returns the families that allow the shape in the region, the
  // cheapest first (spot or on-demand). Each item has the vmHour fields,
  // name, arch, disk and perJob.
  function options(data, region, cpu, gb, spot, jobSec, startSec) {
    const out = [];
    for (const name of Object.keys(data.families).sort()) {
      const p = vmHour(data, region, name, cpu, gb);
      if (!p) continue;
      const vm = spot ? p.spot : p.onDemand;
      if (vm <= 0) continue;
      const disk = diskHour(data, region, name);
      out.push({ ...p, name, arch: data.families[name].arch, vm, disk, perJob: jobCost(data, vm, disk, jobSec, startSec) });
    }
    out.sort((a, b) => a.vm + a.disk - (b.vm + b.disk) || a.name.localeCompare(b.name));
    return out;
  }

  // runOK tells if Cloud Run allows the shape (see the limits above).
  function runOK(cpu, gb) {
    if (cpu < 1) return cpu === 0.5 && gb <= 1 + 1e-9 && gb >= RUN_MIN_GB[0.5] - 1e-9;
    return RUN_CPUS.includes(cpu) && gb <= RUN_GB_PER_CPU * cpu + 1e-9 && gb >= RUN_MIN_GB[cpu] - 1e-9;
  }

  // ceil100ms rounds a time up to 100 ms.
  const ceil100ms = (s) => Math.ceil(s * 10 - 1e-9) / 10;

  // runRequestBilledSec is the billed time of a request-based service job:
  // job + measured request overhead + start and shutdown, no minimum.
  function runRequestBilledSec(data, jobSec) {
    const c = data.consts;
    return ceil100ms(jobSec + c.runRequestOverheadSec + c.runStartStopSec);
  }

  // runJobBilledSec is the billed time of a Cloud Run job: the container
  // life (job + measured overhead), at least the Cloud Run minimum.
  function runJobBilledSec(data, jobSec) {
    const c = data.consts;
    return Math.max(c.runMinBillSec, ceil100ms(jobSec + c.runJobOverheadSec));
  }

  // runRequestCost is the Cloud Run request-based cost of one job of jobSec
  // seconds (one request, after the free tier), or null.
  function runRequestCost(data, region, cpu, gb, jobSec) {
    const r = data.regions[region];
    if (!r || !r.run || !r.run.reqCPU || !runOK(cpu, gb)) return null;
    return runRequestBilledSec(data, jobSec) * (cpu * r.run.reqCPU + gb * r.run.reqGB) + data.runRequest;
  }

  // runJobCost is the cost of one Cloud Run job (one task), or null.
  function runJobCost(data, region, cpu, gb, jobSec) {
    const r = data.regions[region];
    if (!r || !r.run || !r.run.jobCPU || cpu < 1 || !runOK(cpu, gb)) return null;
    return runJobBilledSec(data, jobSec) * (cpu * r.run.jobCPU + gb * r.run.jobGB);
  }

  // cpuSteps is the sorted list of all vCPU counts of all families.
  function cpuSteps(data) {
    const s = new Set();
    for (const f of Object.values(data.families)) {
      f.cpus.forEach((c) => s.add(c));
      if (f.custom) f.customCpus.forEach((c) => s.add(c));
    }
    return [...s].sort((a, b) => a - b);
  }

  // sharedRows returns the shared-core types of a region with a price for
  // the mode, the cheapest first. They use a pd-balanced boot disk.
  function sharedRows(data, region, spot, jobSec, startSec) {
    const r = data.regions[region];
    if (!r || !r.shared) return [];
    const disk = data.consts.bootDiskGB * ((r.disk && r.disk["pd-balanced"]) || data.regions["us-central1"].disk["pd-balanced"] || 0);
    const out = [];
    for (const t of data.shared || []) {
      const p = r.shared[t.name];
      if (!p) continue;
      const vm = spot ? p[1] : p[0];
      if (vm <= 0) continue;
      out.push({ ...t, vm, disk, perJob: jobCost(data, vm, disk, jobSec, startSec) });
    }
    out.sort((a, b) => a.vm - b.vm);
    return out;
  }

  return {
    predefined, customOK, vmHour, diskHour, billedSec, jobCost, closestPredefined, options, runOK,
    runRequestCost, runRequestBilledSec, runJobBilledSec, runJobCost, cpuSteps, sharedRows,
  };
})();
if (typeof module !== "undefined") module.exports = Calc;
