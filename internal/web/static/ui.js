'use strict';

function preference(key, value) {
  try {
    if (value === undefined) return localStorage.getItem(key);
    localStorage.setItem(key, value);
  } catch { /* Настройки необязательны. */ }
}

const menu = document.querySelector('[aria-controls="sidebar"]');
function showMenu(visible) {
  document.documentElement.classList.toggle('collapsed', !visible);
  menu.setAttribute('aria-expanded', String(visible));
}
showMenu(preference('sidebar') !== 'hidden');
menu.hidden = false;
menu.addEventListener('click', () => {
  const visible = menu.getAttribute('aria-expanded') !== 'true';
  showMenu(visible);
  preference('sidebar', visible ? 'visible' : 'hidden');
});

const shortcut = document.querySelector('.global kbd');
if (navigator.platform.startsWith('Mac')) shortcut.textContent = '⌘ K';
shortcut.hidden = false;

const viewKey = document.body.dataset.page + 'View';
function restoreView() {
  const saved = preference(viewKey);
  for (const input of document.querySelectorAll('.views input')) {
    if (input.value === saved) input.checked = true;
  }
}
restoreView();
document.addEventListener('change', event => {
  if (event.target.matches('.views input')) preference(viewKey, event.target.value);
});

// Форма остаётся внутри исходного details и сохраняет владельца и введённые значения.
function showDialog(details) {
  const summary = details.querySelector(':scope > summary');
  const dialog = document.createElement('dialog');
  const header = document.createElement('div');
  header.className = 'section';
  const title = document.createElement('h2');
  title.textContent = summary.getAttribute('aria-label') || summary.textContent.trim();
  dialog.setAttribute('aria-label', title.textContent);
  const close = document.createElement('button');
  close.type = 'button';
  close.className = 'btn';
  close.textContent = '×';
  close.setAttribute('aria-label', 'Закрыть');
  close.addEventListener('click', () => dialog.close());
  header.append(title, close);
  dialog.append(header);
  while (summary.nextSibling) dialog.append(summary.nextSibling);
  details.append(dialog);
  details.open = true;
  dialog.addEventListener('click', event => {
    if (event.target.closest('a[href^="#"]')) dialog.close();
  });
  dialog.addEventListener('close', () => {
    header.remove();
    dialog.replaceWith(...dialog.childNodes);
    details.open = false;
  });
  // Браузер вернёт фокус сам, до отложенного события close.
  summary.focus({ preventScroll: true });
  dialog.showModal();
  dialog.querySelector('input:not([type=hidden], [disabled]), select, textarea')?.focus();
}
if (typeof HTMLDialogElement !== 'undefined' && HTMLDialogElement.prototype.showModal) {
  document.addEventListener('click', event => {
    const summary = event.target.closest('details[data-modal] > summary');
    if (!summary || summary.parentElement.open) return;
    event.preventDefault();
    showDialog(summary.parentElement);
  });
  const invalid = document.querySelector('#add[open]');
  if (invalid) showDialog(invalid);
}

const tip = document.createElement('div');
tip.id = 'tip';
tip.setAttribute('aria-hidden', 'true');
let tipTimer;
function hideTip() {
  clearTimeout(tipTimer);
  tip.remove();
}
function showTip(event) {
  const target = event.target.closest('[data-tip], .item .title');
  if (!target || target.contains(event.relatedTarget)) return;
  const text = target.dataset.tip || (target.scrollWidth > target.clientWidth && target.textContent.trim());
  if (!text) return;
  hideTip();
  tipTimer = setTimeout(() => {
    if (!target.isConnected) return;
    tip.textContent = text;
    (target.closest('dialog') || document.body).append(tip);
    const rect = target.getBoundingClientRect();
    const left = rect.left + (rect.width - tip.offsetWidth) / 2;
    tip.style.left = `${Math.max(6, Math.min(innerWidth - tip.offsetWidth - 6, left))}px`;
    tip.style.top = `${rect.bottom + tip.offsetHeight + 8 < innerHeight ? rect.bottom + 5 : Math.max(6, rect.top - tip.offsetHeight - 5)}px`;
  }, 320);
}
document.addEventListener('pointerover', showTip);
document.addEventListener('pointerout', event => {
  const target = event.target.closest('[data-tip], .item .title');
  if (target && !target.contains(event.relatedTarget)) hideTip();
});
document.addEventListener('focusin', event => {
  if (event.target.matches(':focus-visible')) showTip(event);
});
document.addEventListener('focusout', hideTip);
window.addEventListener('scroll', hideTip, true);
document.addEventListener('keydown', event => {
  if (event.key === 'Escape' && tip.isConnected) {
    event.preventDefault();
    hideTip();
  }
  if ((event.ctrlKey || event.metaKey) && event.code === 'KeyK' && !document.querySelector('dialog[open]')) {
    event.preventDefault();
    document.querySelector('.global input').focus();
  }
});
