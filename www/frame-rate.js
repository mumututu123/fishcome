// The browser supplies display opportunities. A committed step wakes the default
// view; an explicit rate keeps its own phase even when it does not divide the display rate.
export class SeaFrames {
  constructor(draw, request = callback => requestAnimationFrame(callback)) {
    this.draw = draw;
    this.request = request;
    this.rate = null;
    this.active = true;
    this.pending = false;
    this.deadline = 0;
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
    if (this.rate === null) this.refresh();
  }

  refresh() {
    this.dirty = true;
    this.schedule();
  }

  schedule() {
    if (!this.active || this.pending) return;
    this.pending = true;
    this.request(this.frame);
  }

  frame = now => {
    this.pending = false;
    if (!this.active) return;
    // Animation timestamps are rounded by the browser.
    const due = this.rate !== null && now + 0.1 >= this.deadline;
    if (this.dirty || due) {
      this.dirty = false;
      if (due) {
        const interval = 1000 / this.rate;
        const missed = Math.floor((now + 0.1 - this.deadline) / interval);
        this.deadline = this.deadline ? this.deadline + (missed + 1) * interval : now + interval;
      }
      this.draw(now);
    }
    if (this.rate !== null) this.schedule();
  };
}
