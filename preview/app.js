const body = document.getElementById('body');
const count = document.getElementById('count');
if (body && count) {
  const update = () => {
    // 按字符数算，中文一个字算 1，跟 minlength 的计数方式一致
    const n = [...body.value.trim()].length;
    const tpl = n < 30 ? count.dataset.short : count.dataset.ok;
    count.textContent = tpl.replace('{n}', n);
    count.toggleAttribute('data-bad', n > 0 && n < 30);
  };
  body.addEventListener('input', update);
  update();
}

const copy = document.getElementById('copy');
const text = document.getElementById('report-text');
const label = document.getElementById('copy-label');
if (copy && text && label) {
  const idle = label.textContent;
  copy.addEventListener('click', async () => {
    await navigator.clipboard.writeText(text.content.textContent);
    label.textContent = copy.dataset.done;
    setTimeout(() => { label.textContent = idle; }, 2000);
  });
}

for (const a of document.querySelectorAll('a[hreflang]')) {
  a.addEventListener('click', () => {
    // Safari 隐私模式等情况下 localStorage 会抛错；记不住语言只是下次回到按浏览器语言，不影响使用
    try { localStorage.setItem('lang', a.hreflang); } catch {}
  });
}
