// The browser supplies display opportunities. A committed step wakes the default
// view; an explicit rate keeps its own phase even when it does not divide the display rate.
export class SeaFrames {
  constructor(draw, { readTick, request = callback => requestAnimationFrame(callback) } = {}) {
    this.draw = draw;
    this.request = request;
    this.readTick = readTick;
    this.rate = null;
    this.active = true;
    this.pending = null;
    this.deadline = 0;
  }

  setTab(hidden, resume) {
    if (this.pending !== null) cancelAnimationFrame(this.pending);
    this.pending = null;
    this.hidden = hidden;
    if (!hidden) {
      // A second switch can interrupt the first catch-up. Keep its time
      // reference instead of treating an intermediate fish position as live.
      if (resume && this.resume) {
        const priorTarget = this.resume.target + (resume.at - this.resume.at);
        resume = { ...resume, target: Math.max(resume.target, priorTarget) };
      }
      this.settledTick ??= resume?.available;
      const tick = resume && this.readTick();
      this.resume = resume && (tick < resume.available || resume.target - tick >= resume.step) ? resume : undefined;
    }
    this.sampleTick = undefined;
    this.snap = !hidden;
    this.deadline = 0;
    this.immediate = false;
    this.refresh(false);
  }

  setActive(active) {
    if (this.active === active) return;
    this.active = active;
    if (active) this.refresh();
  }

  setRate(rate) {
    if (this.rate === rate) return;
    this.rate = rate;
    this.deadline = 0;
    this.refresh();
  }

  committed() {
    if (this.rate === null || this.resume) this.refresh(false);
  }

  refresh(immediate = true) {
    this.dirty = true;
    this.immediate ||= immediate;
    this.schedule();
  }

  schedule() {
    if (this.hidden || !this.active || this.pending !== null) return;
    this.pending = this.request(this.frame);
  }

  readyAfterReturn(now) {
    const { target, at, step } = this.resume;
    const tick = this.readTick();
    const elapsed = performance.timeOrigin + now - at;
    if (tick >= target + Math.max(0, elapsed - step)) {
      this.resume = undefined;
      this.snap = true;
      return true;
    }
    if (this.immediate || tick === this.settledTick) return true;
    if (tick < this.resume.available) return false;

    // A peer may itself have paused. Sample the progress it actually makes:
    // show its latest state at normal cadence, coalescing batches of old steps.
    if (this.sampleTick === undefined) {
      this.sampleAt = now;
      this.sampleTick = tick;
    }
    if (now - this.sampleAt < step) return false;
    const progress = tick - this.sampleTick;
    this.sampleAt = now;
    this.sampleTick = tick;
    if (progress > step) return false;
    this.settledTick = tick;
    return true;
  }

  frame = now => {
    this.pending = null;
    if (this.hidden || !this.active) return;
    if (this.resume && !this.readyAfterReturn(now)) { this.schedule(); return; }
    // Animation timestamps are rounded by the browser.
    const due = this.rate !== null && now + 0.1 >= this.deadline;
    if (this.dirty || due) {
      this.dirty = false;
      if (due) {
        const interval = 1000 / this.rate;
        const missed = Math.floor((now + 0.1 - this.deadline) / interval);
        this.deadline = this.deadline ? this.deadline + (missed + 1) * interval : now + interval;
      }
      const snap = this.snap || Boolean(this.resume);
      this.snap = this.immediate = false;
      this.draw(now, snap);
      this.settledTick = this.readTick?.();
    }
    if (this.rate !== null) this.schedule();
  };
}
