// Event-delegated micro-interactions so components keep working after HTMX swaps.
(function () {
  var listTokenSeq = 0;
  // 0. Theme persistence (apply saved preference immediately)
  var savedTheme = localStorage.getItem('endfield-theme');
  if (savedTheme === 'light') {
    document.documentElement.classList.remove('dark');
  } else if (savedTheme === 'dark') {
    document.documentElement.classList.add('dark');
  }

  function syncThemeIcons() {
    var isDark = document.documentElement.classList.contains('dark');
    document.querySelectorAll('[data-ui-theme-toggle]').forEach(function (btn) {
      btn.setAttribute('aria-pressed', String(isDark));
      var icon = btn.querySelector('[data-ui-theme-icon]');
      if (icon) icon.textContent = isDark ? 'light_mode' : 'dark_mode';
    });
  }
  syncThemeIcons();

  function prefersReducedMotion() {
    return !!(window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches);
  }

  function leave(el, ms, cls) {
    if (!el || el.dataset.leaving !== undefined) return;
    el.dataset.leaving = '';
    if (cls) el.classList.add(cls);
    var drop = function () { if (el.parentNode) el.remove(); };
    if (prefersReducedMotion()) {
      drop();
      return;
    }
    setTimeout(drop, ms);
  }

  // Schedule auto-dismiss on toasts with data-auto-dismiss="ms"
  function scheduleToastDismiss(root) {
    if (!root || !root.querySelectorAll) return;
    var toasts = root.matches && root.matches('[data-auto-dismiss]')
      ? [root]
      : root.querySelectorAll('[data-auto-dismiss]');
    toasts.forEach(function (el) {
      if (el.dataset.dismissScheduled) return;
      el.dataset.dismissScheduled = '1';
      var ms = Number(el.getAttribute('data-auto-dismiss') || '4500');
      if (ms > 0) {
        setTimeout(function () {
          leave(el, 120);
        }, ms);
      }
    });
  }
  scheduleToastDismiss(document);

  // 1. Click delegation
  document.addEventListener('click', function (e) {
    if (!e.target.closest('[data-component-type="combobox"]')) {
      document.querySelectorAll('[data-ui-combo-list]').forEach(function (l) { l.innerHTML = ''; });
    }

    // Theme toggle
    var themeBtn = e.target.closest('[data-ui-theme-toggle]');
    if (themeBtn) {
      var isDark = document.documentElement.classList.toggle('dark');
      localStorage.setItem('endfield-theme', isDark ? 'dark' : 'light');
      syncThemeIcons();
      return;
    }

    // Copy to clipboard
    var copyBtn = e.target.closest('[data-ui-copy]');
    if (copyBtn) {
      var text = copyBtn.getAttribute('data-ui-copy') || '';
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text);
      }
      var labelEl = copyBtn.querySelector('[data-ui-copy-label]');
      var iconEl = copyBtn.querySelector('.material-symbols-outlined');
      if (labelEl) {
        var orig = labelEl.textContent;
        labelEl.textContent = 'COPIED';
        setTimeout(function () { labelEl.textContent = orig; }, 1400);
      }
      if (iconEl) {
        var origIcon = iconEl.textContent;
        iconEl.textContent = 'check';
        setTimeout(function () { iconEl.textContent = origIcon; }, 1400);
      }
      return;
    }

    // Dismiss toast or alert
    var dismissBtn = e.target.closest('[data-ui-dismiss]');
    if (dismissBtn) {
      var target = dismissBtn.closest('[data-component-type="toast"], [data-component-type="alert"]');
      if (target) leave(target, 120);
      return;
    }

    // Dropdown trigger
    var menuBtn = e.target.closest('[data-ui-dropdown-btn]');
    if (menuBtn) {
      var listId = menuBtn.getAttribute('aria-controls');
      var list = listId && document.getElementById(listId);
      if (list) {
        var open = list.hasAttribute('hidden');
        list.toggleAttribute('hidden', !open);
        menuBtn.setAttribute('aria-expanded', String(open));
      }
      return;
    }

    // Popover trigger
    var popBtn = e.target.closest('[data-ui-popover-btn]');
    if (popBtn) {
      var popId = popBtn.getAttribute('aria-controls');
      var pop = popId && document.getElementById(popId);
      if (pop) {
        var openPop = pop.hasAttribute('hidden');
        pop.toggleAttribute('hidden', !openPop);
        popBtn.setAttribute('aria-expanded', String(openPop));
      }
      return;
    }

    // Close open dropdowns & popovers on outside click
    if (!e.target.closest('[data-component-type="dropdown-menu"]')) {
      document.querySelectorAll('[data-ui-dropdown-btn][aria-expanded="true"]').forEach(function (btn) {
        var l = document.getElementById(btn.getAttribute('aria-controls'));
        if (l) l.setAttribute('hidden', '');
        btn.setAttribute('aria-expanded', 'false');
      });
    }
    if (!e.target.closest('[data-component-type="popover"]')) {
      document.querySelectorAll('[data-ui-popover-btn][aria-expanded="true"]').forEach(function (btn) {
        var p = document.getElementById(btn.getAttribute('aria-controls'));
        if (p) p.setAttribute('hidden', '');
        btn.setAttribute('aria-expanded', 'false');
      });
    }

    // Combobox option selection
    var comboOpt = e.target.closest('[data-ui-combo-option]');
    if (comboOpt) {
      var comboRoot = comboOpt.closest('[data-component-type="combobox"]');
      if (comboRoot) {
        var displayInput = comboRoot.querySelector('[data-ui-combo-input]');
        var valueInput = comboRoot.querySelector('[data-ui-combo-value]');
        var listbox = comboRoot.querySelector('[data-ui-combo-list]');
        if (displayInput) displayInput.value = comboOpt.getAttribute('data-label') || comboOpt.textContent.trim();
        if (valueInput) valueInput.value = comboOpt.getAttribute('data-value') || '';
        if (listbox) listbox.innerHTML = '';
        var comboSubmit = comboRoot.getAttribute('data-ui-combo-submit');
        var comboTarget = comboSubmit && document.getElementById(comboSubmit);
        if (comboTarget) comboTarget.click();
      }
      return;
    }

    // Password reveal toggle
    var pwdBtn = e.target.closest('[data-ui-password-toggle]');
    if (pwdBtn) {
      var input = document.getElementById(pwdBtn.getAttribute('data-ui-password-toggle'));
      var icon = pwdBtn.querySelector('.material-symbols-outlined');
      if (input) {
        var isPwd = input.type === 'password';
        input.type = isPwd ? 'text' : 'password';
        if (icon) icon.textContent = isPwd ? 'visibility_off' : 'visibility';
      }
      return;
    }

    // Numeric stepper
    var stepBtn = e.target.closest('[data-ui-step]');
    if (stepBtn) {
      var root = stepBtn.closest('[data-component-type="stepper"]');
      var valEl = root && root.querySelector('[data-ui-stepper-val]');
      var hiddenInput = root && root.querySelector('input[type="hidden"]');
      if (valEl) {
        var delta = Number(stepBtn.getAttribute('data-ui-step'));
        var min = Number(root.getAttribute('data-min') || '0');
        var max = Number(root.getAttribute('data-max') || '10');
        var next = Math.min(max, Math.max(min, Number(valEl.textContent) + delta));
        valEl.textContent = String(next);
        if (hiddenInput) hiddenInput.value = String(next);
      }
      return;
    }

    // Switch toggle
    var sw = e.target.closest('[data-ui-switch]');
    if (sw) {
      if (sw.hasAttribute('disabled')) return;
      var nextChecked = sw.getAttribute('aria-checked') !== 'true';
      sw.setAttribute('aria-checked', String(nextChecked));
      var knob = sw.firstElementChild;
      if (nextChecked) {
        sw.className = 'relative inline-flex items-center w-11 h-6 rounded-xs bg-endfield-volt p-0.5 shrink-0 transition-colors duration-state-change';
        if (knob) knob.className = 'w-5 h-5 rounded-xs bg-dark-on-primary translate-x-5 transition-transform duration-state-change';
      } else {
        sw.className = 'relative inline-flex items-center w-11 h-6 rounded-xs bg-light-surface-container-highest dark:bg-dark-surface-container-highest border border-light-outline-variant dark:border-dark-outline-variant p-0.5 shrink-0 transition-colors duration-state-change';
        if (knob) knob.className = 'w-5 h-5 rounded-xs bg-light-on-surface-variant dark:bg-dark-on-surface-variant transition-transform duration-state-change';
      }
      var switchState = sw.querySelector('[data-ui-switch-state]');
      if (switchState) switchState.textContent = nextChecked ? 'Enabled' : 'Disabled';
      var switchInputId = sw.getAttribute('data-ui-switch-input');
      if (switchInputId) {
        var switchInput = document.getElementById(switchInputId);
        if (switchInput) switchInput.value = String(nextChecked);
      }
      var switchFormId = sw.getAttribute('data-ui-switch-submit');
      if (switchFormId) {
        var switchForm = document.getElementById(switchFormId);
        if (switchForm && switchForm.requestSubmit) switchForm.requestSubmit();
      }
      return;
    }

    var listAdd = e.target.closest('[data-ui-list-add]');
    if (listAdd) {
      var listEditor = listAdd.closest('[data-ui-list-editor]');
      var listTemplate = listEditor && listEditor.querySelector('template[data-ui-list-template]');
      var listRows = listEditor && listEditor.querySelector('[data-ui-list-rows]');
      if (listTemplate && listRows && listTemplate.content.firstElementChild) {
        var listClone = listTemplate.content.firstElementChild.cloneNode(true);
        listTokenSeq += 1;
        var listToken = String(Date.now()) + '-' + String(listTokenSeq);
        var listTargets = [listClone].concat(Array.prototype.slice.call(listClone.querySelectorAll('[name], [id], [value], [for]')));
        listTargets.forEach(function (node) {
          ['name', 'id', 'value', 'for'].forEach(function (attr) {
            var attrValue = node.getAttribute(attr);
            if (attrValue && attrValue.indexOf('__ROW__') !== -1) {
              node.setAttribute(attr, attrValue.split('__ROW__').join(listToken));
            }
          });
        });
        listRows.appendChild(listClone);
      }
      return;
    }

    var listMoveUp = e.target.closest('[data-ui-list-up]');
    if (listMoveUp) {
      var upRow = listMoveUp.closest('[data-ui-list-row]');
      var upPrev = upRow && upRow.previousElementSibling;
      if (upRow && upPrev) upRow.parentNode.insertBefore(upRow, upPrev);
      return;
    }

    var listMoveDown = e.target.closest('[data-ui-list-down]');
    if (listMoveDown) {
      var downRow = listMoveDown.closest('[data-ui-list-row]');
      var downNext = downRow && downRow.nextElementSibling;
      if (downRow && downNext) downRow.parentNode.insertBefore(downNext, downRow);
      return;
    }

    var listRemove = e.target.closest('[data-ui-list-remove]');
    if (listRemove) {
      var listRow = listRemove.closest('[data-ui-list-row]');
      if (listRow && listRow.parentNode) listRow.parentNode.removeChild(listRow);
      return;
    }

    // Mobile sidebar toggle
    var sidebarToggle = e.target.closest('[data-ui-sidebar-toggle]');
    if (sidebarToggle) {
      var sidebar = document.getElementById(sidebarToggle.getAttribute('data-ui-sidebar-toggle'));
      if (sidebar) sidebar.classList.toggle('hidden');
      return;
    }

    // Close drawer overlay
    var closeDrawer = e.target.closest('[data-ui-close-drawer]');
    if (closeDrawer) {
      var drawer = closeDrawer.closest('[data-component-type="drawer"]');
      if (drawer) leave(drawer, 120, 'drawer-leaving');
      return;
    }

    // Table select-all checkbox
    var selectAll = e.target.closest('[data-ui-select-all]');
    if (selectAll) {
      var tbl = selectAll.closest('table');
      if (tbl) {
        tbl.querySelectorAll('[data-ui-row-select]').forEach(function (cb) {
          cb.checked = selectAll.checked;
        });
      }
      return;
    }

    // Native <dialog> open / close
    var openModal = e.target.closest('[data-ui-open-modal]');
    if (openModal) {
      var dlg = document.getElementById(openModal.getAttribute('data-ui-open-modal'));
      if (dlg && typeof dlg.showModal === 'function') dlg.showModal();
      return;
    }
    var closeModal = e.target.closest('[data-ui-close-modal]');
    if (closeModal) {
      var parentDlg = closeModal.closest('dialog');
      if (parentDlg && typeof parentDlg.close === 'function') parentDlg.close();
      return;
    }
  });

  // 2. Input delegation: range slider output sync
  document.addEventListener('input', function (e) {
    var slider = e.target.closest('[data-ui-slider]');
    if (!slider) return;
    var outId = slider.getAttribute('data-ui-slider-out');
    var scale = Number(slider.getAttribute('data-ui-slider-scale') || '100');
    var out = outId && document.getElementById(outId);
    if (out) out.textContent = (Number(slider.value) / scale).toFixed(2);
  });

  document.addEventListener('keydown', function (e) {
    var comboInput = e.target.closest('[data-ui-combo-input]');
    if (!comboInput) return;
    var comboRoot = comboInput.closest('[data-component-type="combobox"]');
    if (e.key === 'Escape') {
      var list = comboRoot && comboRoot.querySelector('[data-ui-combo-list]');
      if (list) list.innerHTML = '';
      return;
    }
    if (e.key !== 'Enter') return;
    var submitId = comboRoot && comboRoot.getAttribute('data-ui-combo-submit');
    var target = submitId && document.getElementById(submitId);
    if (!target) return;
    e.preventDefault();
    target.click();
  });

  // 3. Global keyboard shortcuts (Cmd/Ctrl+K for Command Palette, Escape for drawers)
  document.addEventListener('keydown', function (e) {
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
      e.preventDefault();
      var palette = document.getElementById('command-palette-dialog');
      if (palette) {
        if (palette.open) {
          palette.close();
        } else {
          palette.showModal();
          var inp = palette.querySelector('input');
          if (inp) inp.focus();
        }
      }
    } else if (e.key === 'Escape') {
      document.querySelectorAll('[data-component-type="drawer"]').forEach(function (d) { leave(d, 120, 'drawer-leaving'); });
    }
  });

  function watchRestart(root) {
    if (!root || !root.querySelector) return;
    var node = root.matches && root.matches('[data-restart-wait]')
      ? root
      : root.querySelector('[data-restart-wait]');
    if (!node || node.dataset.restartWatched) return;
    node.dataset.restartWatched = '1';
    var addr = node.getAttribute('data-restart-addr') || '';
    if (addr && addr !== location.host) {
      var target = addr.indexOf('://') === -1 ? 'http://' + addr : addr;
      node.textContent = '';
      var label = document.createElement('span');
      label.className = 'font-mono text-label-sm uppercase tracking-wider';
      label.textContent = 'Restarted on ' + addr;
      var link = document.createElement('a');
      link.href = target;
      link.className = 'break-all font-mono text-mono-sm underline';
      link.textContent = target;
      node.appendChild(label);
      node.appendChild(link);
      return;
    }
    var startedAt = Date.now();
    var sawFailure = false;
    var poll = function () {
      fetch('/healthz', { cache: 'no-store' })
        .then(function (res) {
          if (!res.ok) throw new Error(String(res.status));
          return res.text();
        })
        .then(function () {
          if (sawFailure || Date.now() - startedAt >= 3000) {
            location.reload();
            return;
          }
          setTimeout(poll, 1000);
        })
        .catch(function () {
          sawFailure = true;
          setTimeout(poll, 1000);
        });
    };
    setTimeout(poll, 1000);
  }

  // 4. HTMX integration: auto-open OOB modals & auto-dismiss OOB toasts
  document.addEventListener('htmx:afterSwap', function (e) {
    syncThemeIcons();
    if (!e.target) return;
    var dlg = e.target.querySelector && e.target.querySelector('dialog[data-auto-open="true"]');
    if (dlg && !dlg.open) dlg.showModal();
    scheduleToastDismiss(e.target);
    watchRestart(e.target);
  });
  document.addEventListener('htmx:oobAfterSwap', function (e) {
    syncThemeIcons();
    if (!e.target) return;
    var dlg = e.target.querySelector && e.target.querySelector('dialog[data-auto-open="true"]');
    if (dlg && !dlg.open) dlg.showModal();
    scheduleToastDismiss(e.target);
    watchRestart(e.target);
  });

  // 5. Intercept hx-confirm to render Endfield tactical ConfirmDialog instead of window.confirm
  document.addEventListener('htmx:confirm', function (e) {
    if (!e.detail || !e.detail.question) return;
    var confirmDlg = document.getElementById('endfield-confirm-dialog');
    if (!confirmDlg || typeof confirmDlg.showModal !== 'function') return;
    e.preventDefault();
    if (confirmDlg.open) confirmDlg.close();
    var msgEl = confirmDlg.querySelector('[data-confirm-message]');
    var okBtn = confirmDlg.querySelector('[data-confirm-accept]');
    var cancelBtn = confirmDlg.querySelector('[data-confirm-cancel]');
    if (msgEl) msgEl.textContent = e.detail.question;
    var source = e.detail.elt && e.detail.elt.closest ? e.detail.elt.closest('[data-confirm-label], [data-confirm-tone]') : null;
    var label = source && source.getAttribute('data-confirm-label');
    var tone = source && source.getAttribute('data-confirm-tone');
    if (okBtn) {
      okBtn.textContent = label || 'Confirm';
      okBtn.className = tone === 'danger' ? 'btn btn-danger' : 'btn btn-primary';
    }
    var titleEl = confirmDlg.querySelector('#endfield-confirm-title');
    if (titleEl) titleEl.textContent = label || 'Confirm action';
    var iconEl = confirmDlg.querySelector('[data-confirm-icon]');
    if (iconEl) {
      if (tone === 'danger') {
        iconEl.textContent = 'warning';
        iconEl.className = 'material-symbols-outlined shrink-0 text-headline-sm text-light-error dark:text-dark-error';
      } else {
        iconEl.textContent = 'bolt';
        iconEl.className = 'material-symbols-outlined shrink-0 text-headline-sm ef-accent-on';
      }
    }

    var cleanup = function () {
      if (okBtn) okBtn.onclick = null;
      if (cancelBtn) cancelBtn.onclick = null;
    };
    var onAccept = function () {
      cleanup();
      confirmDlg.close();
      e.detail.issueRequest(true);
    };
    var onCancel = function () {
      cleanup();
      confirmDlg.close();
    };
    confirmDlg.addEventListener('close', cleanup, { once: true });
    if (okBtn) okBtn.onclick = onAccept;
    if (cancelBtn) cancelBtn.onclick = onCancel;
    if (!confirmDlg.open) confirmDlg.showModal();
    var focusTarget = confirmDlg.querySelector('footer [data-confirm-cancel]') || cancelBtn;
    if (focusTarget) focusTarget.focus();
  });
})();
