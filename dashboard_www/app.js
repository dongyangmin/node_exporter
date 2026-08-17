const colors = ['#62d26f','#55a7ff','#ffac4d','#d875ff','#36cfc9','#ff6b81','#ffd666','#597ef7','#73d13d','#b37feb','#ff7a45','#13c2c2'];
const labels = {cpu:'CPU',memory:'内存',load1:'1m',load5:'5m',load15:'15m',diskRead:'读取',diskWrite:'写入',netReceive:'接收',netTransmit:'发送'};
let timer;

function fmt(v, unit) {
  if (v == null || !Number.isFinite(v)) return '--';
  if (unit === '%') return v.toFixed(1) + '%';
  if (unit === 'B/s' || unit === 'bytes') {
    const units = unit === 'B/s' ? ['B/s','KiB/s','MiB/s','GiB/s'] : ['B','KiB','MiB','GiB'];
    let i = 0;
    while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
    return v.toFixed(i ? 1 : 0) + ' ' + units[i];
  }
  if (unit === 'cores') return v.toFixed(3) + ' 核';
  return v.toFixed(2);
}

function seriesFor(canvas, points) {
  if (canvas.dataset.series) return canvas.dataset.series.split(',');
  const prefix = canvas.dataset.prefix || '';
  const latest = points.at(-1)?.data || {};
  const available = Object.keys(latest).filter(k => k.startsWith(prefix)).sort((a,b) => (latest[b] || 0) - (latest[a] || 0));
  if (canvas._selectedSeries && available.includes(canvas._selectedSeries)) return [canvas._selectedSeries];
  return available.slice(0, 12);
}

function displayName(name) {
  const dot = name.indexOf('.');
  return dot >= 0 ? name.slice(dot + 1) : labels[name] || name;
}

function filterGroup(canvas) {
  return canvas.dataset.prefix?.startsWith('disk') ? 'disk' : canvas.dataset.prefix?.startsWith('service') ? 'service' : '';
}

function draw(canvas, points, names, unit) {
  const ratio = devicePixelRatio || 1;
  const box = canvas.getBoundingClientRect();
  const w = Math.max(300, box.width), h = Math.max(180, box.height);
  canvas.width = w * ratio; canvas.height = h * ratio;
  const c = canvas.getContext('2d');
  c.scale(ratio, ratio); c.clearRect(0, 0, w, h);
  const legendRows = Math.max(1, Math.ceil(names.length / 3));
  const pad = {l:58,r:14,t:10 + legendRows * 18,b:28};
  const values = points.flatMap(p => names.map(n => p.data[n]).filter(Number.isFinite));
  const max = Math.max(1, ...values) * 1.1, min = 0;
  canvas._chartState = {points,names,unit,w,h,pad,max,min};

  c.strokeStyle = '#263241'; c.fillStyle = '#91a0b2'; c.font = '11px system-ui';
  for (let i = 0; i <= 4; i++) {
    const y = pad.t + (h-pad.t-pad.b)*i/4;
    c.beginPath(); c.moveTo(pad.l,y); c.lineTo(w-pad.r,y); c.stroke();
    c.fillText(fmt(max-(max-min)*i/4,unit),4,y+4);
  }
  if (points.length < 2 || !names.length) {
    c.fillText(names.length ? '等待至少两个采样点…' : '暂无匹配指标',pad.l+10,h/2);
    return;
  }
  const t0 = points[0].time, t1 = points.at(-1).time;
  names.forEach((name,index) => {
    c.strokeStyle = colors[index % colors.length]; c.lineWidth = 1.7; c.beginPath();
    let started = false;
    points.forEach(p => {
      const v = p.data[name]; if (!Number.isFinite(v)) return;
      const x = pad.l+(p.time-t0)/(t1-t0)*(w-pad.l-pad.r);
      const y = pad.t+(max-v)/(max-min)*(h-pad.t-pad.b);
      started ? c.lineTo(x,y) : c.moveTo(x,y); started = true;
    });
    c.stroke();
    const col=index%3,row=Math.floor(index/3),lx=pad.l+col*(w-pad.l-pad.r)/3,ly=14+row*18;
    c.fillStyle=colors[index%colors.length]; c.fillRect(lx,ly-8,9,9);
    c.fillStyle='#91a0b2'; c.fillText(displayName(name),lx+13,ly);
  });

  const hover = canvas._hover;
  if (hover && points[hover.pointIndex] && names.includes(hover.name)) {
    const point = points[hover.pointIndex], value = point.data[hover.name];
    if (Number.isFinite(value)) {
      const x=pad.l+(point.time-t0)/(t1-t0)*(w-pad.l-pad.r);
      const y=pad.t+(max-value)/(max-min)*(h-pad.t-pad.b);
      c.strokeStyle='rgba(255,255,255,.38)'; c.lineWidth=1; c.beginPath(); c.moveTo(x,pad.t); c.lineTo(x,h-pad.b); c.stroke();
      c.fillStyle=colors[names.indexOf(hover.name)%colors.length]; c.beginPath(); c.arc(x,y,4.5,0,Math.PI*2); c.fill();
      c.strokeStyle='#fff'; c.lineWidth=1.5; c.stroke();
    }
  }
  c.fillStyle='#91a0b2'; c.fillText(new Date(t0).toLocaleTimeString(),pad.l,h-7);
  c.textAlign='right'; c.fillText(new Date(t1).toLocaleTimeString(),w-pad.r,h-7); c.textAlign='left';
}

function bindHover(canvas) {
  if (canvas._hoverBound) return;
  canvas._hoverBound = true;
  const panel = canvas.closest('.panel');
  const tooltip = document.createElement('div');
  tooltip.className = 'chart-tooltip hidden'; panel.appendChild(tooltip);
  canvas.addEventListener('mousemove', event => {
    const s=canvas._chartState; if (!s || s.points.length < 2 || !s.names.length) return;
    const rect=canvas.getBoundingClientRect(),mx=event.clientX-rect.left,my=event.clientY-rect.top;
    if (mx<s.pad.l || mx>s.w-s.pad.r || my<s.pad.t || my>s.h-s.pad.b) { tooltip.classList.add('hidden'); canvas._hover=null; draw(canvas,s.points,s.names,s.unit); return; }
    const ratio=(mx-s.pad.l)/(s.w-s.pad.l-s.pad.r),target=s.points[0].time+ratio*(s.points.at(-1).time-s.points[0].time);
    let pointIndex=0,bestTime=Infinity;
    s.points.forEach((p,i)=>{const d=Math.abs(p.time-target);if(d<bestTime){bestTime=d;pointIndex=i}});
    const point=s.points[pointIndex]; let name='',bestY=Infinity;
    s.names.forEach(n=>{const v=point.data[n];if(!Number.isFinite(v))return;const y=s.pad.t+(s.max-v)/(s.max-s.min)*(s.h-s.pad.t-s.pad.b),d=Math.abs(y-my);if(d<bestY){bestY=d;name=n}});
    if (!name) return;
    canvas._hover={pointIndex,name}; draw(canvas,s.points,s.names,s.unit);
    tooltip.innerHTML=`<time>${new Date(point.time).toLocaleString()}</time><strong>${displayName(name)}</strong><span>${fmt(point.data[name],s.unit)}</span>`;
	tooltip.classList.remove('hidden');
    tooltip.style.left=Math.min(panel.clientWidth-tooltip.offsetWidth-8,mx+24)+'px';
    tooltip.style.top=Math.max(40,Math.min(panel.clientHeight-tooltip.offsetHeight-8,event.clientY-panel.getBoundingClientRect().top+12))+'px';
  });
  canvas.addEventListener('mouseleave',()=>{tooltip.classList.add('hidden');canvas._hover=null;const s=canvas._chartState;if(s)draw(canvas,s.points,s.names,s.unit)});
}

function updateSeriesFilter(canvas, points) {
  if (!canvas.dataset.prefix) return;
  const latest=points.at(-1)?.data||{},prefix=canvas.dataset.prefix;
  const available=Object.keys(latest).filter(k=>k.startsWith(prefix)).sort((a,b)=>displayName(a).localeCompare(displayName(b)));
  const panel=canvas.closest('.panel');
  let select=panel.querySelector('.series-filter');
  if (!select) {
    select=document.createElement('select'); select.className='series-filter'; select.setAttribute('aria-label','选择显示对象');
    panel.insertBefore(select,canvas);
    select.addEventListener('change',()=>{
      const selectedName=displayName(select.value),group=filterGroup(canvas);
      document.querySelectorAll('canvas[data-prefix]').forEach(target=>{
        if(filterGroup(target)!==group)return;
        const matching=Object.keys(target._chartState?.points.at(-1)?.data||{}).find(key=>key.startsWith(target.dataset.prefix)&&displayName(key)===selectedName);
        target._selectedSeries=select.value?matching||'':'';
        const targetSelect=target.closest('.panel').querySelector('.series-filter');if(targetSelect)targetSelect.value=target._selectedSeries;
        const state=target._chartState;if(state){target._hover=null;draw(target,state.points,seriesFor(target,state.points),state.unit)}
      });
    });
  }
  const selected=canvas._selectedSeries||'';
  const signature=available.join('\n');
  if(select.dataset.signature!==signature){
    select.dataset.signature=signature;
    select.replaceChildren(new Option('全部对象',''),...available.map(name=>new Option(displayName(name),name)));
  }
  if(selected&&available.includes(selected)){select.value=selected}else{canvas._selectedSeries='';select.value=''}
}

async function load() {
  try {
    const seconds=document.querySelector('#range').value;
    const r=await fetch('/api/dashboard/history?seconds='+seconds,{cache:'no-store'});
    if(!r.ok) throw new Error(r.statusText);
    const {points}=await r.json(),last=points.at(-1)?.data||{};
    document.querySelector('#cpuNow').textContent=fmt(last.cpu,'%');
    document.querySelector('#memoryNow').textContent=fmt(last.memory,'%');
    document.querySelector('#loadNow').textContent=fmt(last.load1,'');
    document.querySelector('#sampleNow').textContent=points.length+' 个样本';
    document.querySelectorAll('.dashboard-view:not(.hidden) canvas').forEach(el=>{bindHover(el);updateSeriesFilter(el,points);draw(el,points,seriesFor(el,points),el.dataset.unit)});
    document.querySelector('#notice').classList.add('hidden');
  } catch(e) {
    const n=document.querySelector('#notice'); n.textContent='Dashboard 数据加载失败：'+e.message; n.classList.remove('hidden');
  }
}

function schedule(){clearInterval(timer);const seconds=Number(document.querySelector('#refresh').value);if(seconds)timer=setInterval(load,seconds*1000)}
function formatBytes(value){return fmt(Number(value)||0,'bytes')}
async function loadSettings(){const r=await fetch('/api/dashboard/config',{cache:'no-store'});if(!r.ok)throw new Error(await r.text());const s=await r.json();document.querySelector('#sqliteEnabled').checked=!!s.enabled;document.querySelector('#databaseDir').textContent=s.directory;document.querySelector('#databaseFile').textContent=s.database;document.querySelector('#databaseSize').textContent=formatBytes(s.size_bytes);document.querySelector('#prometheusRegisterURL').value=s.prometheus_register_url||'';document.querySelector('#businessServices').value=(s.business_services||[]).join('\n');document.querySelector('#processes').value=(s.processes||[]).join('\n');const m=document.querySelector('#settingsMessage');m.textContent=s.last_error||'';m.classList.toggle('hidden',!s.last_error)}
function closeSettings(){document.querySelector('#settingsModal').classList.add('hidden')}
document.querySelector('#openSettings').onclick=async()=>{document.querySelector('#settingsModal').classList.remove('hidden');try{await loadSettings()}catch(e){const m=document.querySelector('#settingsMessage');m.textContent=e.message;m.classList.remove('hidden')}};
document.querySelector('#closeSettings').onclick=closeSettings;document.querySelector('#cancelSettings').onclick=closeSettings;document.querySelector('[data-close-settings]').onclick=closeSettings;
function configLines(id){return document.querySelector(id).value.split(/\r?\n/).map(x=>x.trim()).filter(Boolean)}
document.querySelector('#saveSettings').onclick=async()=>{const button=document.querySelector('#saveSettings');button.disabled=true;try{const business_services=configLines('#businessServices'),processes=configLines('#processes');if(business_services.length>10)throw new Error('最多只能配置 10 个业务');if(processes.length>10)throw new Error('最多只能配置 10 个进程');const body={sqlite_enabled:document.querySelector('#sqliteEnabled').checked,prometheus_register_url:document.querySelector('#prometheusRegisterURL').value.trim(),business_services,processes};const r=await fetch('/api/dashboard/config',{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)});if(!r.ok)throw new Error(await r.text());await loadSettings();setTimeout(closeSettings,300)}catch(e){const m=document.querySelector('#settingsMessage');m.textContent=e.message;m.classList.remove('hidden')}finally{button.disabled=false}};
document.querySelectorAll('[data-dashboard]').forEach(button=>button.onclick=()=>{document.querySelectorAll('[data-dashboard]').forEach(x=>x.classList.toggle('active',x===button));document.querySelectorAll('[data-dashboard-view]').forEach(x=>x.classList.toggle('hidden',x.dataset.dashboardView!==button.dataset.dashboard));load()});
document.querySelector('#refreshNow').onclick=load;document.querySelector('#range').onchange=load;document.querySelector('#refresh').onchange=schedule;
window.addEventListener('resize',load);load();schedule();
