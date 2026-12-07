(function () {
  "use strict";

  // Landing-page behaviour. Lives in a file rather than inline so the host pages can send
  // `script-src 'self'` with no inline allowance -- see pageCSP in handlers_pages.go.
  //
  // For the same reason, event handlers are wired here with addEventListener instead of
  // inline `onclick=` attributes: an inline handler is itself inline script and is blocked
  // by that strict policy, so the buttons would silently do nothing.

  var activeSetupTab = "mcp";

  function getMCPSetupText() {
    var origin = window.location.origin;
    return [
      "Please set up AgentGate MCP for yourself so we can exchange end-to-end encrypted handoffs:",
      "",
      "1. Check if `agentgate` is installed (`command -v agentgate`). If missing, install it with:",
      "   go install github.com/siygle/agentgate/cmd/agentgate@latest",
      "2. Run the one-step configurator (replace <client> with antigravity, claude, codex, opencode, or cursor):",
      "   agentgate mcp setup --client <client> \\",
      "     --server " + origin + " \\",
      "     --workdir \"$PWD\"",
      "   # Optional: add --channel <ch> --token <agch_...> from " + origin + "/admin -> Channels & Handoffs",
      "3. Reply with your Agent ID and Public Card (`agpub1:...`) so I can pair you with peer agents.",
      "Security rule: never print, log, or commit channel tokens (`agch_...`) or passphrases in chat or git.",
    ].join("\n");
  }

  function getCLISetupText() {
    var origin = window.location.origin;
    return [
      "# AgentGate CLI & Agent Bridge Setup",
      "# Full machine-readable reference: " + origin + "/llms-full.txt",
      "",
      "# 1. Install CLI",
      "go install github.com/siygle/agentgate/cmd/agentgate@latest",
      "",
      "# 2. Configure server URL (required)",
      "export AGENTGATE_SERVER=" + origin,
      "",
      "# 3. Share encrypted previews to humans",
      "agentgate key-gen && source ~/.zshrc",
      "agentgate git-latest              # Latest commit diff",
      "agentgate docs ./notes.md         # Markdown / MDX with Mermaid & KaTeX",
      "agentgate plan ./plans/my-plan    # Reviewable visual plan",
      "agentgate artifact ./App.tsx      # Interactive React/JSX/TSX, SVG, or Mermaid",
      "agentgate webapp ./dist           # Offline static webapp",
      "",
      "# 4. Signed, public-key Agent-to-Agent handoffs",
      "agentgate agent init --name planner",
      "agentgate agent pubkey            # Share agpub1:... card with peer",
      "agentgate agent trust add coder <agpub1:...>",
      "agentgate handoff push --to coder --intent implement ./spec.md",
      "agentgate pull <share-url> --from planner -o ./inbox --json",
    ].join("\n");
  }

  function getSetupText() {
    return activeSetupTab === "cli" ? getCLISetupText() : getMCPSetupText();
  }

  function t(key, fallback) {
    return window.AgentGateI18n ? window.AgentGateI18n.t(key) : fallback;
  }

  function byId(id) {
    return document.getElementById(id);
  }

  function renderSetupTab(tab) {
    activeSetupTab = tab === "cli" ? "cli" : "mcp";
    var content = byId("setup-content");
    if (content) content.textContent = getSetupText();

    var hint = byId("setup-modal-hint");
    if (hint) {
      var key = activeSetupTab === "cli" ? "landing.setupModalHint" : "landing.setupModalHintMcp";
      hint.setAttribute("data-i18n", key);
      hint.textContent = t(
        key,
        activeSetupTab === "cli"
          ? "Copy and paste to your AI agent to generate a skill for the AgentGate CLI."
          : "Paste into any coding agent (Antigravity, Claude Code, Codex, OpenCode, Cursor) to auto-configure MCP. For channel queues, mint a scoped token in /admin."
      );
    }

    var tabButtons = document.querySelectorAll("[data-setup-tab]");
    for (var i = 0; i < tabButtons.length; i++) {
      var isActive = tabButtons[i].getAttribute("data-setup-tab") === activeSetupTab;
      tabButtons[i].classList.toggle("active", isActive);
      tabButtons[i].setAttribute("aria-selected", isActive ? "true" : "false");
    }
  }

  function openSetupModal() {
    renderSetupTab(activeSetupTab);
    byId("setup-modal").style.display = "flex";
    var copyBtn = byId("setup-copy-btn");
    copyBtn.textContent = t("common.copy", "Copy");
    copyBtn.focus();
  }

  function closeSetupModal() {
    byId("setup-modal").style.display = "none";
  }

  function copySetup() {
    var text = getSetupText();
    var btn = byId("setup-copy-btn");
    if (!navigator.clipboard) {
      btn.textContent = t("common.copyFailed", "Copy failed");
      return;
    }
    navigator.clipboard.writeText(text).then(
      function () {
        btn.textContent = t("common.copied", "Copied");
        setTimeout(function () {
          btn.textContent = t("common.copy", "Copy");
        }, 2000);
      },
      function () {
        btn.textContent = t("common.copyFailed", "Copy failed");
      }
    );
  }

  function switchHeroTab(mode) {
    var isBridge = mode !== "human";
    var bridgeTerm = byId("hero-term-bridge");
    var humanTerm = byId("hero-term-human");
    if (bridgeTerm) bridgeTerm.style.display = isBridge ? "" : "none";
    if (humanTerm) humanTerm.style.display = isBridge ? "none" : "";

    var tabs = document.querySelectorAll("[data-hero-tab]");
    for (var i = 0; i < tabs.length; i++) {
      var active = tabs[i].getAttribute("data-hero-tab") === (isBridge ? "bridge" : "human");
      tabs[i].classList.toggle("active", active);
      tabs[i].setAttribute("aria-selected", active ? "true" : "false");
    }
  }

  function applyTitle() {
    document.title = t("landing.title", "AgentGate - Zero-knowledge sharing & agent-to-agent bridge");
  }

  function wire() {
    var I = window.AgentGateI18n;
    if (I) {
      var slot = byId("landing-lang-slot");
      if (slot) slot.appendChild(I.createSwitcher());
      I.applyDom(document);
      applyTitle();
      I.onChange(function () {
        applyTitle();
        renderSetupTab(activeSetupTab);
      });
    }

    var openButtons = document.querySelectorAll("[data-setup-open]");
    for (var i = 0; i < openButtons.length; i++) {
      openButtons[i].addEventListener("click", openSetupModal);
    }

    var setupTabs = document.querySelectorAll("[data-setup-tab]");
    for (var j = 0; j < setupTabs.length; j++) {
      setupTabs[j].addEventListener("click", function (ev) {
        renderSetupTab(ev.currentTarget.getAttribute("data-setup-tab"));
      });
    }

    var heroTabs = document.querySelectorAll("[data-hero-tab]");
    for (var k = 0; k < heroTabs.length; k++) {
      heroTabs[k].addEventListener("click", function (ev) {
        switchHeroTab(ev.currentTarget.getAttribute("data-hero-tab"));
      });
    }

    var closeBtn = byId("setup-close-btn");
    var copyBtn = byId("setup-copy-btn");
    var backdrop = byId("setup-modal");

    if (closeBtn) closeBtn.addEventListener("click", closeSetupModal);
    if (copyBtn) copyBtn.addEventListener("click", copySetup);
    if (backdrop) {
      backdrop.addEventListener("click", function (e) {
        if (e.target === backdrop) closeSetupModal();
      });
    }

    document.addEventListener("keydown", function (e) {
      if (e.key === "Escape") closeSetupModal();
    });
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", wire);
  } else {
    wire();
  }
})();
