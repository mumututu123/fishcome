const frameAt60Hz = 1000 / 60;
const presentationBudget = 20;
const upcomingStepWindow = 5;

// The browser supplies display opportunities. A committed step wakes the default
// view; an explicit rate keeps its own phase even when it does not divide the display rate.
export class SeaFrames {
  constructor(draw, { readTick, step, stepIn, canDraw, request = callback => requestAnimationFrame(callback) } = {}) {
    this.draw = draw;
    this.request = request;
    this.readTick = readTick;
    this.step = step;
    this.stepIn = stepIn;
    this.canDraw = canDraw;
    this.rate = null;
    this.active = true;
    this.pending = null;
    this.deadline = 0;
    this.lead = 0;
  }

  setTab(hidden, resume) {
    if (this.pending !== null) cancelAnimationFrame(this.pending);
    this.pending = null;
    this.clearCommit();
    this.reservedAfterTick = undefined;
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
    this.freshStep = false;
    this.snap = !hidden;
    this.deadline = 0;
    this.lead = 0;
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
    this.lead = 0;
    this.freshStep = false;
    this.clearCommit();
    this.reservedAfterTick = undefined;
    this.refresh();
  }

  rebase(tick) {
    this.clearCommit();
    this.reservedAfterTick = undefined;
    this.freshStep = false;
    if (tick < this.settledTick) {
      this.settledTick = tick;
      this.resume = undefined;
      this.sampleTick = undefined;
    }
  }

  waitForCommit(id, now = performance.now()) {
    if (!(this.rate * this.step > 1000) || 1000 / this.rate <= presentationBudget) return;
    // Let the new positions use the due frame. Keep the previous positions
    // drawable if the result is still pending after the short wait.
    if (this.pendingCommit?.expected) this.pendingCommit.id = id;
    else if (this.reservedAfterTick === undefined || this.reservedAfterTick !== this.readTick?.()) {
      this.pendingCommit = { id, until: now + frameAt60Hz };
    }
  }

  clearCommit(id) {
    if (id !== undefined && this.pendingCommit?.id !== id) return;
    this.pendingCommit = undefined;
    if (this.commitTimer !== undefined) {
      clearTimeout(this.commitTimer);
      this.commitTimer = undefined;
      if (id !== undefined) this.releaseCommitFrame();
    }
  }

  releaseCommitFrame = () => {
    this.commitTimer = undefined;
    this.pendingCommit = undefined;
    if (!this.hidden && this.active && !this.resume) this.drawDue(performance.now());
  };

  committed() {
    const advanced = this.readTick?.() > this.settledTick;
    if (advanced) this.clearCommit();
    const followsSteps = this.rate === null || this.rate * this.step >= 1000;
    if (followsSteps && !this.resume && advanced) this.freshStep = true;
    if (this.rate === null || this.resume) this.refresh(false);
    return this.freshStep;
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
    const displayInterval = now - this.lastRefresh;
    // One missed pulse should not hide a recent display opportunity from the commit reservation.
    const reservationInterval = displayInterval * 2 >= presentationBudget && this.displayInterval > 0
      ? Math.min(displayInterval, this.displayInterval) : displayInterval;
    this.displayInterval = displayInterval;
    this.lastRefresh = now;
    if (this.resume && !this.readyAfterReturn(now)) { this.schedule(); return; }
    this.drawDue(now, reservationInterval);
    if (this.rate !== null) this.schedule();
  };

  presentCommitted = (now = performance.now()) => {
    if (this.freshStep && !this.hidden && this.active && !this.resume) this.drawDue(now);
  };

  drawDue(now, reservationInterval) {
    const interval = this.rate === null ? 0 : 1000 / this.rate;
    // Animation timestamps are rounded by the browser.
    const due = interval && now + 0.1 >= this.deadline - this.lead;
    const early = interval && this.freshStep && this.deadline - now < interval;
    const refreshed = this.dirty && (!interval || this.immediate || this.snap);
    if ((refreshed || due || early) && (!this.canDraw || this.canDraw())) {
      if (!this.resume && !this.freshStep && !refreshed && reservationInterval > 0) {
        if (!this.pendingCommit && due && interval > presentationBudget && this.rate * this.step > 1000 &&
            reservationInterval * 2 < presentationBudget && this.reservedAfterTick !== this.readTick?.()) {
          const startsIn = this.stepIn?.();
          // Avoid submitting old positions just before the worker starts the new step.
          if (startsIn >= 0 && startsIn <= upcomingStepWindow) {
            this.pendingCommit = { expected: true, until: performance.now() + startsIn + frameAt60Hz };
          }
        }
        if (this.pendingCommit) {
          const intervals = this.pendingCommit.expected ? 1 : 2;
          const cutoff = Math.min(this.pendingCommit.until, this.lastDraw + interval + presentationBudget - intervals * reservationInterval);
          const remaining = cutoff - performance.now();
          if (remaining > 0) {
            if (this.pendingCommit.expected) this.reservedAfterTick = this.readTick?.();
            this.commitTimer ??= setTimeout(this.releaseCommitFrame, remaining);
            return;
          }
        }
      }
      if (this.commitTimer !== undefined || this.pendingCommit?.expected) this.clearCommit();
      this.dirty = false;
      if (due || early) {
        // Ease back to the scheduled phase. Leave room for a missed display
        // pulse so returning from an early frame does not leave a visible gap.
        this.lead = Math.max(0, this.deadline - now - interval / 8);
        const missed = Math.max(0, Math.floor((now + 0.1 - this.deadline) / interval));
        this.deadline = this.deadline ? this.deadline + (missed + 1) * interval : now + interval;
        if (this.freshStep && interval > presentationBudget && this.displayInterval * 2 < presentationBudget &&
            this.rate * this.step > 1000 && this.rate * this.step % 1000 === 0) {
          const elapsed = this.step - this.stepIn?.();
          if (elapsed >= 0 && elapsed <= presentationBudget) {
            // Align recurring frame slots with the settlement clock so old
            // positions do not keep taking the slot just before each step.
            const offset = presentationBudget / 2 - elapsed;
            this.deadline = now + interval + offset;
            // Allow one refresh for the next callback and two for its presentation.
            this.lead = Math.max(0, offset + 3 * this.displayInterval - presentationBudget);
          }
        }
      }
      this.freshStep = false;
      const snap = this.snap || Boolean(this.resume);
      this.snap = this.immediate = false;
      this.draw(now, snap);
      this.lastDraw = Math.max(now, performance.now());
      this.settledTick = this.readTick?.();
    }
  }
}
