const body = document.getElementById('body');
const count = document.getElementById('count');
if (body && count) {
  const update = () => {
    // 按字符数算，跟服务端校验用的 utf8.RuneCountInString 一致
    const n = [...body.value.trim()].length;
    const short = n < Number(count.dataset.min);
    count.textContent = (short ? count.dataset.short : count.dataset.ok).replace('{n}', n);
    count.toggleAttribute('data-bad', n > 0 && short);
  };
  body.addEventListener('input', update);
  update();
}

// 长边超过这个像素数的图先缩小：Claude 读图时也会缩到更小，再大看不出差别
const maxEdge = 2560;

// shrink 在上传前压缩图片：缩小尺寸，能导出 WebP 的浏览器转成 WebP，比原图小才用。GIF 可能是动图，不动
const shrink = async (file) => {
  if (file.type === 'image/gif') return file;
  let bmp;
  try {
    bmp = await createImageBitmap(file);
  } catch {
    return file;
  }
  const scale = Math.min(1, maxEdge / Math.max(bmp.width, bmp.height));
  const canvas = document.createElement('canvas');
  canvas.width = Math.round(bmp.width * scale);
  canvas.height = Math.round(bmp.height * scale);
  canvas.getContext('2d').drawImage(bmp, 0, 0, canvas.width, canvas.height);
  bmp.close();
  const encode = (type) => new Promise((resolve) => canvas.toBlob(resolve, type, 0.9));
  let blob = await encode('image/webp');
  // 不支持导出 WebP 的浏览器按标准退回 PNG：这时只缩小尺寸，格式跟原图一样
  if (blob?.type !== 'image/webp' && scale < 1) blob = await encode(file.type);
  if (!blob || blob.size >= file.size) return file;
  return new File([blob], file.name.replace(/\.\w+$/, '') + '.' + blob.type.split('/')[1], { type: blob.type });
};

// 这里查张数和大小只为提交前提示，服务端 readImages 还会再查
const picker = document.querySelector('[data-images]');
if (picker) {
  const input = picker.querySelector('input[type="file"]');
  const list = picker.querySelector('[data-previews]');
  const hint = picker.querySelector('[data-images-hint]');
  const idle = hint.textContent;
  const types = input.accept.split(',');
  const submit = input.form.querySelector('button[type="submit"]:not([formaction])');
  const files = [];
  // 改反馈时，已有的图没勾删除的也占名额
  const room = () => Number(input.dataset.max) - picker.querySelectorAll('input[name="drop"]:not(:checked)').length;
  const render = () => {
    const dt = new DataTransfer();
    for (const f of files) dt.items.add(f);
    input.files = dt.files;
    for (const img of list.querySelectorAll('img')) URL.revokeObjectURL(img.src);
    list.replaceChildren(...files.map((f, i) => {
      const li = document.createElement('li');
      li.className = 'flex flex-col items-start gap-1';
      const img = document.createElement('img');
      Object.assign(img, { src: URL.createObjectURL(f), alt: f.name, className: 'size-20 rounded-md object-cover ring-1 ring-zinc-950/10 dark:ring-white/10' });
      const btn = document.createElement('button');
      Object.assign(btn, { type: 'button', textContent: list.dataset.remove, className: 'cursor-pointer text-sm/5 text-zinc-500 hover:text-zinc-950 sm:text-xs/5 dark:text-zinc-400 dark:hover:text-white' });
      btn.addEventListener('click', () => {
        files.splice(i, 1);
        render();
      });
      li.append(img, btn);
      return li;
    }));
  };
  const add = async (picked) => {
    const problems = [];
    if (submit) submit.disabled = true;
    for (const f of picked) {
      if (!types.includes(f.type)) {
        problems.push(hint.dataset.badType.replace('{name}', f.name));
        continue;
      }
      if (files.length >= room()) {
        problems.push(hint.dataset.tooMany);
        break;
      }
      const small = await shrink(f);
      if (small.size > Number(input.dataset.bytes)) {
        problems.push(hint.dataset.tooBig.replace('{name}', f.name));
        continue;
      }
      files.push(small);
    }
    if (submit) submit.disabled = false;
    render();
    hint.textContent = problems.length ? problems.join(' ') : idle;
    hint.toggleAttribute('data-bad', problems.length > 0);
  };
  // 新选的文件会替换掉文件框里原有的，所以先存到 files 再一起放回去
  input.addEventListener('change', () => add([...input.files]));
  input.form.addEventListener('paste', (e) => {
    const imgs = [...e.clipboardData.files].filter((f) => f.type.startsWith('image/'));
    if (imgs.length === 0) return;
    e.preventDefault();
    add(imgs);
  });
}

// 内网用 http 访问时不是安全上下文，浏览器不提供 navigator.clipboard，只能用 execCommand
const writeClipboard = async (s) => {
  if (navigator.clipboard && window.isSecureContext) {
    await navigator.clipboard.writeText(s);
    return;
  }
  const ta = document.createElement('textarea');
  ta.value = s;
  ta.setAttribute('readonly', '');
  ta.style.position = 'fixed';
  ta.style.opacity = '0';
  document.body.append(ta);
  ta.select();
  const ok = document.execCommand('copy');
  ta.remove();
  if (!ok) throw new Error('copy failed');
};

const copy = document.getElementById('copy');
const text = document.getElementById('report-text');
const label = document.getElementById('copy-label');
if (copy && text && label) {
  const idle = label.textContent;
  copy.addEventListener('click', async () => {
    await writeClipboard(text.content.textContent);
    label.textContent = copy.dataset.done;
    setTimeout(() => { label.textContent = idle; }, 2000);
  });
}

for (const btn of document.querySelectorAll('[data-more]')) {
  const list = document.getElementById(btn.getAttribute('aria-controls'));
  const rest = [...list.querySelectorAll(':scope > [hidden]')];
  const step = Number(btn.dataset.step);
  btn.addEventListener('click', () => {
    for (const el of rest.splice(0, step)) el.hidden = false;
    btn.textContent = btn.dataset.tpl.replace('{n}', rest.length);
    btn.hidden = rest.length === 0;
  });
}

// 已读按浏览器记在 localStorage：messages.delivered_at 只说明会话或本机收到了反馈，看不出看页面的人有没有看过回复
const msgLink = document.querySelector('a[data-msg-at]');
if (msgLink) {
  const key = 'hourensou-msg-seen';
  const at = Number(msgLink.dataset.msgAt);
  const seen = Number(localStorage.getItem(key) || 0);
  if (msgLink.getAttribute('aria-current') === 'page') {
    // 先按上次记下的时间标出新的几条再更新记录：这次打开时红点留着，下次打开才消失
    for (const li of document.querySelectorAll('[data-item-at]')) {
      const dot = li.querySelector('[data-item-dot]');
      if (Number(li.dataset.itemAt) > seen) {
        dot.setAttribute('data-new', '');
        dot.title = dot.dataset.newTitle;
      }
    }
    localStorage.setItem(key, msgLink.dataset.msgAll);
  } else msgLink.querySelector('[data-msg-dot]').hidden = at <= seen;
}

// 今天完成的任务标题左边的蓝点：点开过的记在这个浏览器里不再亮。只留页面上还亮着的编号，第二天这些任务不算今天完成，记录也随之清掉
const fresh = document.querySelectorAll('a[data-fresh]');
if (fresh.length) {
  const key = 'hourensou-done-seen';
  const today = [...fresh].map((a) => a.dataset.fresh);
  const seen = JSON.parse(localStorage.getItem(key) || '[]').filter((id) => today.includes(id));
  localStorage.setItem(key, JSON.stringify(seen));
  for (const a of fresh) {
    const dot = a.parentElement.querySelector('[data-dot]');
    dot.hidden = seen.includes(a.dataset.fresh);
    a.addEventListener('click', () => {
      if (!seen.includes(a.dataset.fresh)) seen.push(a.dataset.fresh);
      localStorage.setItem(key, JSON.stringify(seen));
      dot.hidden = true;
    });
  }
}

// 删除这类改不回来的操作，提交前再问一次
for (const form of document.querySelectorAll('form[data-confirm]')) {
  form.addEventListener('submit', (e) => {
    if (!window.confirm(form.dataset.confirm)) e.preventDefault();
  });
}
for (const btn of document.querySelectorAll('button[data-confirm]')) {
  btn.addEventListener('click', (e) => {
    if (!window.confirm(btn.dataset.confirm)) e.preventDefault();
  });
}

// 设置页的来源：勾够数量才能合并、删除；合并时弹窗选留哪个名字，默认第一个勾选的，列表按任务数排，就是用得最多的
const labels = document.querySelector('form[data-labels]');
if (labels) {
  const boxes = [...labels.querySelectorAll('input[name="pick"]')];
  const sync = () => {
    const n = boxes.filter((b) => b.checked).length;
    for (const btn of labels.querySelectorAll('[data-pick-min]')) btn.disabled = n < Number(btn.dataset.pickMin);
  };
  for (const b of boxes) b.addEventListener('change', sync);
  sync();
  const dialog = labels.querySelector('dialog');
  const keep = dialog.querySelector('[data-keep]');
  labels.querySelector('[data-merge]').addEventListener('click', () => {
    keep.replaceChildren(...boxes.filter((b) => b.checked).map((b, i) => {
      const row = document.createElement('label');
      row.className = 'flex items-center gap-2';
      const radio = document.createElement('input');
      Object.assign(radio, { type: 'radio', name: 'keep', value: b.value, className: 'size-4', checked: i === 0 });
      row.append(radio, document.createTextNode(b.value));
      return row;
    }));
    dialog.showModal();
  });
}

// 编辑页的来源：一个人一个标签。CUSTOM: HTML 没有多值的文字输入，标签输入只能自己拼
const sources = document.querySelector('[data-sources]');
if (sources) {
  const chips = sources.querySelector('[data-chips]');
  const entry = sources.querySelector('[data-entry]');
  const tpl = sources.querySelector('template[data-chip-tpl]');
  const names = () => [...chips.querySelectorAll('[data-chip] input')].map((i) => i.value);
  const sync = () => {
    const have = names();
    for (const b of sources.querySelectorAll('[data-add]')) b.hidden = have.includes(b.dataset.add);
  };
  // 分隔符跟服务端 store.SplitSources 一致
  const add = (raw) => {
    for (const n of raw.split(/[、,，]/).map((s) => s.trim()).filter(Boolean)) {
      if (names().includes(n)) continue;
      const chip = tpl.content.firstElementChild.cloneNode(true);
      chip.querySelector('input').value = n;
      chip.querySelector('[data-name]').textContent = n;
      chip.querySelector('[data-remove]').setAttribute('aria-label', sources.dataset.removeLabel.replace('{name}', n));
      entry.before(chip);
    }
    entry.value = '';
    sync();
  };
  entry.addEventListener('keydown', (e) => {
    if (e.isComposing) return;
    if (e.key === 'Enter' && entry.value.trim()) {
      e.preventDefault();
      add(entry.value);
    } else if (e.key === 'Backspace' && !entry.value) {
      [...chips.querySelectorAll('[data-chip]')].at(-1)?.remove();
      sync();
    }
  });
  // 输入法打出的「、」和从提示列表里点选的名字都不经过 keydown，在 input 里接住。
  // 点选时各浏览器给的事件不一样：有的不是 InputEvent，有的是 inputType 为 insertReplacementText 的 InputEvent
  entry.addEventListener('input', (e) => {
    if (e.isComposing) return;
    const picked = !(e instanceof InputEvent) || e.inputType === 'insertReplacementText';
    if (picked || /[、,，]/.test(entry.value)) add(entry.value);
  });
  entry.addEventListener('blur', () => add(entry.value));
  chips.addEventListener('click', (e) => {
    const btn = e.target.closest('[data-remove]');
    if (!btn) return;
    btn.closest('[data-chip]').remove();
    sync();
    entry.focus();
  });
  for (const b of sources.querySelectorAll('[data-add]')) {
    b.addEventListener('click', () => {
      add(b.dataset.add);
      entry.focus();
    });
  }
}

for (const btn of document.querySelectorAll('[data-open]')) {
  btn.addEventListener('click', () => document.getElementById(btn.dataset.open).showModal());
}
for (const btn of document.querySelectorAll('dialog [data-close]')) {
  btn.addEventListener('click', () => btn.closest('dialog').close());
}

// 分享里的复制链接。同事用局域网地址打开的页面不算安全环境，没有 navigator.clipboard，退回选中后 execCommand
for (const btn of document.querySelectorAll('[data-copy]')) {
  const label = btn.textContent;
  btn.addEventListener('click', async () => {
    const input = document.getElementById(btn.dataset.copy);
    try {
      await navigator.clipboard.writeText(input.value);
    } catch {
      input.select();
      document.execCommand('copy');
    }
    btn.textContent = btn.dataset.done;
    setTimeout(() => { btn.textContent = label; }, 2000);
  });
}
