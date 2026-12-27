"use strict";
// Plays the transcripts in #demo. All texts are in the HTML.
(() => {
  const root = document.getElementById("demo");
  if (!root) return;

  const PACE = 1150; // ms per step
  let timer = 0;
  let observer = null;

  // Puts the static transcript back.
  const giveUp = (error) => {
    clearTimeout(timer);
    observer?.disconnect();
    root.removeAttribute("data-ready");
    for (const el of root.querySelectorAll("article")) el.hidden = false;
    for (const el of root.querySelectorAll('[role="group"], #demo-replay, #demo-next')) el.hidden = true;
    console.error(error);
  };
  const safely = (fn) => (...args) => {
    try { fn(...args); } catch (error) { giveUp(error); }
  };

  safely(() => {
    const find = (selector) => {
      const el = root.querySelector(selector);
      if (!el) throw new Error("demo: missing " + selector);
      return el;
    };
    const group = find('[role="group"]');
    const replay = find("#demo-replay");
    const next = find("#demo-next");
    const status = find('[role="status"]');
    const picks = [...group.querySelectorAll("[data-play]")];
    const cases = new Map(picks.map((button) => {
      const article = find(`article[data-case="${button.dataset.play}"]`);
      return [button.dataset.play, { article, steps: [...article.querySelectorAll("li[data-step]")] }];
    }));
    const still = matchMedia("(prefers-reduced-motion: reduce)");

    let current = picks[0].dataset.play;
    let count = 0; // steps shown

    const stop = () => {
      clearTimeout(timer);
      timer = 0;
    };

    // The person took over, so nothing starts by itself any more, and a screen
    // reader may say each step.
    const takeOver = () => {
      status.setAttribute("aria-live", "polite");
      observer?.disconnect();
      observer = null;
      stop();
    };

    const show = (n, state, announce = true) => {
      const { steps } = cases.get(current);
      count = n;
      steps.forEach((li, i) => li.toggleAttribute("data-shown", i < n));
      const last = steps[n - 1];
      root.dataset.state = n === steps.length ? "done" : state;
      replay.textContent = replay.dataset[root.dataset.state];
      if (last) {
        root.dataset.step = last.dataset.step;
        root.dataset.at = last.dataset.at;
      } else {
        delete root.dataset.step;
        delete root.dataset.at;
      }
      status.textContent = last && announce ? last.dataset.say : "";
    };

    const select = (name) => {
      current = name;
      root.dataset.case = name;
      for (const [key, { article, steps }] of cases) {
        article.hidden = key !== name;
        if (article.hidden) for (const li of steps) li.removeAttribute("data-shown");
      }
      for (const button of picks) button.setAttribute("aria-pressed", String(button.dataset.play === name));
    };

    const advance = safely(() => {
      show(count + 1, "running");
      if (count < cases.get(current).steps.length) timer = setTimeout(advance, PACE);
    });

    const finish = (announce) => show(cases.get(current).steps.length, "done", announce);

    const play = (name) => {
      stop();
      select(name);
      if (still.matches) {
        finish(true);
      } else {
        count = 0;
        advance();
      }
    };

    for (const button of picks) {
      button.addEventListener("click", safely(() => {
        takeOver();
        play(button.dataset.play);
      }));
    }
    // Pauses a run, goes on with one, or begins again.
    replay.addEventListener("click", safely(() => {
      const { state } = root.dataset;
      takeOver();
      if (state === "running") show(count, "idle");
      else if (state === "idle" && count && !still.matches) advance();
      else play(current);
    }));
    next.addEventListener("click", safely(() => {
      takeOver();
      // After the last step it begins again.
      show(count < cases.get(current).steps.length ? count + 1 : 1, "idle");
    }));
    still.addEventListener("change", safely(() => {
      if (!still.matches) return;
      const running = root.dataset.state === "running";
      takeOver();
      if (running || !count) finish(false);
    }));

    select(current);
    if (still.matches || !("IntersectionObserver" in window)) {
      finish(false);
    } else {
      show(0, "idle");
      // Starts when the buttons are well inside the window.
      observer = new IntersectionObserver(safely((entries) => {
        if (!entries.some((entry) => entry.isIntersecting)) return;
        observer.disconnect();
        status.setAttribute("aria-live", "off"); // Nobody asked for this run.
        play(current);
      }), { rootMargin: "0px 0px -25% 0px" });
      observer.observe(group.parentElement);
    }

    for (const el of [group, replay, next]) el.hidden = false;
    root.dataset.ready = "true";
  })();
})();
