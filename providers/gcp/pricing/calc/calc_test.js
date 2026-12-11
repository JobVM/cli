// Tests of calc.js. Run: node calc_test.js [data.json cases.json]
// Without arguments, it checks the shape rules and the cost formula with
// small hand-made data. With arguments, it prints the results of the cases
// as JSON (the Go test TestCalculatorJS compares them with the Go code).
"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const Calc = require("./calc.js");

if (process.argv.length > 3) {
  const data = JSON.parse(fs.readFileSync(process.argv[2], "utf8"));
  const cases = JSON.parse(fs.readFileSync(process.argv[3], "utf8"));
  const out = cases.map((c) => {
    const p = Calc.vmHour(data, c.region, c.family, c.cpu, c.gb);
    const disk = Calc.diskHour(data, c.region, c.family);
    return {
      ok: p !== null,
      type: p ? p.type : "",
      onDemand: p ? p.onDemand : 0,
      spot: p ? p.spot : 0,
      job: p ? Calc.jobCost(data, p.spot, disk, c.sec, data.consts.startSec) : 0,
      run: Calc.runRequestCost(data, c.region, c.cpu, c.gb, c.sec),
      runJob: Calc.runJobCost(data, c.region, c.cpu, c.gb, c.sec),
    };
  });
  process.stdout.write(JSON.stringify(out));
  process.exit(0);
}

const data = {
  shared: [{ name: "e2-micro", vcpus: 2, gb: 1 }, { name: "g1-small", vcpus: 1, gb: 1.7 }],
  consts: { startSec: 30, minBillSec: 60, bootDiskGB: 75, runRequestOverheadSec: 7.3, runStartStopSec: 2,
    runJobOverheadSec: 7.2, runMinBillSec: 60 },
  runRequest: 4e-7,
  families: {
    n2: { arch: "x64", cpus: [2, 4, 8], ratios: { highcpu: 1, standard: 4, highmem: 8 }, custom: true,
      customCpus: [2, 4, 6, 8], gbMin: 0.5, gbMax: 8, hyperdisk: false },
    e2: { arch: "x64", cpus: [2, 4], ratios: { standard: 4 }, custom: true, customCpus: [2, 4], gbMin: 0.5, gbMax: 8,
      hyperdisk: false },
    c4a: { arch: "arm64", cpus: [1, 2, 4], ratios: { standard: 4 }, custom: false, customCpus: [], gbMin: 0, gbMax: 0,
      hyperdisk: true },
  },
  regions: {
    "us-central1": {
      rates: { n2: [0.03, 0.004, 0.01, 0.002], e2: [0.02, 0.003, 0, 0], c4a: [0.03, 0.0035, 0.015, 0.002] },
      custom: { n2: [0.0315, 0.0042, 0.009, 0.0105, 0.0021, 0.005], e2: [0.021, 0.00315, 0, 0.011, 0.0016, 0] },
      disk: { "pd-balanced": 0.0001, "hyperdisk-balanced": 0.00008 },
      run: { tier: 1, reqCPU: 0.000024, reqGB: 0.0000025, jobCPU: 0.000018, jobGB: 0.000002 },
      shared: { "e2-micro": [0.008, 0.002], "g1-small": [0.0257, 0] },
    },
  },
};
const close = (a, b) => assert.ok(Math.abs(a - b) < 1e-12, `${a} != ${b}`);

// Predefined shapes.
let p = Calc.vmHour(data, "us-central1", "n2", 4, 16);
assert.equal(p.type, "n2-standard-4");
assert.equal(p.custom, false);
close(p.onDemand, 4 * 0.03 + 16 * 0.004);
close(p.spot, 4 * 0.01 + 16 * 0.002);

// Custom shapes: vCPU steps, memory range, 256 MB steps, extended memory.
p = Calc.vmHour(data, "us-central1", "n2", 6, 12);
assert.equal(p.type, "n2-custom-6-12288");
close(p.onDemand, 6 * 0.0315 + 12 * 0.0042);
p = Calc.vmHour(data, "us-central1", "n2", 4, 48);
assert.equal(p.type, "n2-custom-4-49152");
close(p.onDemand, 4 * 0.0315 + 32 * 0.0042 + 16 * 0.009);
close(p.spot, 4 * 0.0105 + 32 * 0.0021 + 16 * 0.005);
assert.equal(Calc.vmHour(data, "us-central1", "n2", 5, 10), null, "5 vCPU is not a custom n2 step");
assert.equal(Calc.vmHour(data, "us-central1", "n2", 4, 1.5), null, "below 0.5 GB per vCPU");
assert.equal(Calc.vmHour(data, "us-central1", "n2", 4, 8.1), null, "not a 256 MB step");
assert.equal(Calc.vmHour(data, "us-central1", "e2", 4, 48), null, "e2 has no extended memory");
assert.equal(Calc.vmHour(data, "us-central1", "c4a", 2, 6), null, "c4a has no custom types");
assert.equal(Calc.vmHour(data, "us-central1", "e2", 4, 16).spot, 0, "no spot price");

// Cost of a job: per second, at least 60 s, with the start time.
close(Calc.billedSec(data, 5, 30), 60);
close(Calc.billedSec(data, 45, 30), 75);
close(Calc.jobCost(data, 0.36, 0, 5, 30), 0.006);
close(Calc.jobCost(data, 0.36, 0.0075, 300, 30), (0.3675 * 330) / 3600);
close(Calc.diskHour(data, "us-central1", "c4a"), 75 * 0.00008);

// Options: only families with the shape, the cheapest first; spot needs a spot price.
let o = Calc.options(data, "us-central1", 4, 16, true, 60, 30);
assert.deepEqual(o.map((x) => x.name), ["n2", "c4a"]);
o = Calc.options(data, "us-central1", 4, 16, false, 60, 30);
assert.deepEqual(o.map((x) => x.name), ["e2", "c4a", "n2"]);

// The closest predefined type of a custom shape.
const c = Calc.closestPredefined(data, "us-central1", "n2", 4, 20, false);
assert.equal(c.type, "n2-highmem-4");

// Cloud Run: limits, billed time with the measured overhead, cost.
assert.equal(Calc.runOK(1, 2), true);
assert.equal(Calc.runOK(0.5, 1), true);
assert.equal(Calc.runOK(0.5, 2), false, "below 1 vCPU: at most 1 GiB");
assert.equal(Calc.runOK(3, 6), false);
assert.equal(Calc.runOK(1, 8), false);
close(Calc.runRequestBilledSec(data, 5), 14.3); // 5 + 7.3 + 2, no minimum
close(Calc.runRequestBilledSec(data, 4.01), 13.4); // 100 ms steps
close(Calc.runJobBilledSec(data, 5), 60); // 1 minute minimum
close(Calc.runJobBilledSec(data, 55), 62.2);
close(Calc.runRequestCost(data, "us-central1", 1, 2, 5), 14.3 * (0.000024 + 2 * 0.0000025) + 4e-7);
close(Calc.runRequestCost(data, "us-central1", 0.5, 1, 5), 14.3 * (0.5 * 0.000024 + 0.0000025) + 4e-7);
close(Calc.runJobCost(data, "us-central1", 1, 2, 5), 60 * (0.000018 + 2 * 0.000002));
assert.equal(Calc.runJobCost(data, "us-central1", 0.5, 1, 5), null, "Cloud Run jobs need 1 vCPU or more");
assert.equal(Calc.runRequestCost(data, "us-central1", 16, 64, 5), null);

// Shared-core types: spot needs a spot price; the cheapest first.
let sh = Calc.sharedRows(data, "us-central1", false, 300, 30);
assert.deepEqual(sh.map((x) => x.name), ["e2-micro", "g1-small"]);
close(sh[0].perJob, ((0.008 + 75 * 0.0001) * 330) / 3600);
sh = Calc.sharedRows(data, "us-central1", true, 300, 30);
assert.deepEqual(sh.map((x) => x.name), ["e2-micro"]);

assert.deepEqual(Calc.cpuSteps(data), [1, 2, 4, 6, 8]);
console.log("calc_test.js: ok");
