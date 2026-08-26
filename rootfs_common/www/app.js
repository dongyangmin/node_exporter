const colors = ['#62d26f','#55a7ff','#ffac4d','#d875ff','#36cfc9','#ff6b81','#ffd666','#597ef7','#73d13d','#b37feb','#ff7a45','#13c2c2'];
const labels = {cpu:'CPU',memory:'内存',load1:'1m',load5:'5m',load15:'15m',diskRead:'读取',diskWrite:'写入',netReceive:'接收',netTransmit:'发送'};
let timer;
let loadController;
let lastDashboardData;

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
  if (unit === 'KB') return v.toFixed(1) + ' KB';
  if (unit === 'MB') return v.toFixed(1) + ' MB';
  if (unit === 'ratio') return (v * 100).toFixed(1) + '%';
  if (unit === 'kops') return v.toFixed(2) + ' 千次';
  if (unit === '/s') return v.toFixed(2) + '/s';
  if (unit === 's') return v.toFixed(2) + ' s';
  return v.toFixed(2);
}

function seriesFor(canvas, data) {
  if (canvas.dataset.series) return canvas.dataset.series.split(',');
  const prefix = canvas.dataset.prefix || '';
  const lastIndex=data.times.length-1;
  const available = Object.keys(data.series).filter(k => k.startsWith(prefix)).sort((a,b) => (data.series[b]?.[lastIndex] || 0) - (data.series[a]?.[lastIndex] || 0));
  if (canvas._selectedObject) return available.filter(name => objectName(name) === canvas._selectedObject).slice(0, 12);
  return available.slice(0, 12);
}

function objectName(name) {
  const separator=name.lastIndexOf('|');
  if(separator>=0) return name.slice(separator+1);
  const dot=name.indexOf('.');
  return dot>=0?name.slice(dot+1):labels[name]||name;
}

function displayName(name) {
  const separator=name.lastIndexOf('|');
  if(separator>=0){const dot=name.indexOf('.');return name.slice(dot+1,separator)+' · '+name.slice(separator+1)}
  const dot = name.indexOf('.');
  return dot >= 0 ? name.slice(dot + 1) : labels[name] || name;
}

function filterGroup(canvas) {
  return canvas.dataset.prefix?.startsWith('disk') ? 'disk' : canvas.dataset.prefix?.startsWith('service') ? 'service' : '';
}

function draw(canvas, data, names, unit) {
	const {times,series}=data;
  const ratio = devicePixelRatio || 1;
  const box = canvas.getBoundingClientRect();
  const w = Math.max(300, box.width), h = Math.max(180, box.height);
  canvas.width = w * ratio; canvas.height = h * ratio;
  const c = canvas.getContext('2d');
  c.scale(ratio, ratio); c.clearRect(0, 0, w, h);
  const legendRows = Math.max(1, Math.ceil(names.length / 3));
  const pad = {l:58,r:14,t:10 + legendRows * 18,b:28};
  const values = names.flatMap(name => (series[name]||[]).filter(Number.isFinite));
  const max = Math.max(1, ...values) * 1.1, min = 0;
	const t0=canvas._rangeFrom??times[0],t1=canvas._rangeTo??times.at(-1);
	canvas._chartState = {data,names,unit,w,h,pad,max,min,t0,t1};

  c.strokeStyle = '#333333'; c.fillStyle = '#aaaaaa'; c.font = '11px system-ui';
  for (let i = 0; i <= 4; i++) {
    const y = pad.t + (h-pad.t-pad.b)*i/4;
    c.beginPath(); c.moveTo(pad.l,y); c.lineTo(w-pad.r,y); c.stroke();
    c.fillText(fmt(max-(max-min)*i/4,unit),4,y+4);
  }
  if (times.length < 2 || !names.length) {
    c.fillText(names.length ? '等待至少两个采样点…' : '暂无匹配指标',pad.l+10,h/2);
    return;
  }
	names.forEach((name,index) => {
    c.strokeStyle = colors[index % colors.length]; c.lineWidth = 1.7; c.beginPath();
    let started = false;
	times.forEach((time,pointIndex) => {
	  const v = series[name]?.[pointIndex]; if (!Number.isFinite(v)) return;
	  const x = pad.l+(time-t0)/(t1-t0)*(w-pad.l-pad.r);
      const y = pad.t+(max-v)/(max-min)*(h-pad.t-pad.b);
      started ? c.lineTo(x,y) : c.moveTo(x,y); started = true;
    });
    c.stroke();
    const col=index%3,row=Math.floor(index/3),lx=pad.l+col*(w-pad.l-pad.r)/3,ly=14+row*18;
    c.fillStyle=colors[index%colors.length]; c.fillRect(lx,ly-8,9,9);
    c.fillStyle='#aaaaaa'; c.fillText(displayName(name),lx+13,ly);
  });

  const hover = canvas._hover;
  if (hover && times[hover.pointIndex] != null && names.includes(hover.name)) {
    const pointTime = times[hover.pointIndex], value = series[hover.name]?.[hover.pointIndex];
    if (Number.isFinite(value)) {
      const x=pad.l+(pointTime-t0)/(t1-t0)*(w-pad.l-pad.r);
      const y=pad.t+(max-value)/(max-min)*(h-pad.t-pad.b);
      c.strokeStyle='rgba(255,255,255,.38)'; c.lineWidth=1; c.beginPath(); c.moveTo(x,pad.t); c.lineTo(x,h-pad.b); c.stroke();
      c.fillStyle=colors[names.indexOf(hover.name)%colors.length]; c.beginPath(); c.arc(x,y,4.5,0,Math.PI*2); c.fill();
      c.strokeStyle='#fff'; c.lineWidth=1.5; c.stroke();
    }
  }
  c.fillStyle='#aaaaaa'; c.fillText(new Date(t0).toLocaleTimeString(),pad.l,h-7);
  c.textAlign='right'; c.fillText(new Date(t1).toLocaleTimeString(),w-pad.r,h-7); c.textAlign='left';
}

function bindHover(canvas) {
  if (canvas._hoverBound) return;
  canvas._hoverBound = true;
  const panel = canvas.closest('.panel');
  const tooltip = document.createElement('div');
  tooltip.className = 'chart-tooltip hidden'; panel.appendChild(tooltip);
  canvas.addEventListener('mousemove', event => {
    const s=canvas._chartState; if (!s || s.data.times.length < 2 || !s.names.length) return;
    const rect=canvas.getBoundingClientRect(),mx=event.clientX-rect.left,my=event.clientY-rect.top;
    if (mx<s.pad.l || mx>s.w-s.pad.r || my<s.pad.t || my>s.h-s.pad.b) { tooltip.classList.add('hidden'); canvas._hover=null; draw(canvas,s.data,s.names,s.unit); return; }
	const ratio=(mx-s.pad.l)/(s.w-s.pad.l-s.pad.r),target=s.t0+ratio*(s.t1-s.t0);
    let pointIndex=0,bestTime=Infinity;
    s.data.times.forEach((time,i)=>{const d=Math.abs(time-target);if(d<bestTime){bestTime=d;pointIndex=i}});
    const pointTime=s.data.times[pointIndex]; let name='',bestY=Infinity;
    s.names.forEach(n=>{const v=s.data.series[n]?.[pointIndex];if(!Number.isFinite(v))return;const y=s.pad.t+(s.max-v)/(s.max-s.min)*(s.h-s.pad.t-s.pad.b),d=Math.abs(y-my);if(d<bestY){bestY=d;name=n}});
    if (!name) return;
    canvas._hover={pointIndex,name}; draw(canvas,s.data,s.names,s.unit);
    tooltip.innerHTML=`<time>${new Date(pointTime).toLocaleString()}</time><strong>${displayName(name)}</strong><span>${fmt(s.data.series[name]?.[pointIndex],s.unit)}</span>`;
	tooltip.classList.remove('hidden');
    tooltip.style.left=Math.min(panel.clientWidth-tooltip.offsetWidth-8,mx+24)+'px';
    tooltip.style.top=Math.max(40,Math.min(panel.clientHeight-tooltip.offsetHeight-8,event.clientY-panel.getBoundingClientRect().top+12))+'px';
  });
  canvas.addEventListener('mouseleave',()=>{tooltip.classList.add('hidden');canvas._hover=null;const s=canvas._chartState;if(s)draw(canvas,s.data,s.names,s.unit)});
}

function updateSeriesFilter(canvas, data) {
  if (!canvas.dataset.prefix) return;
  const prefix=canvas.dataset.prefix;
  const available=Object.keys(data.series).filter(k=>k.startsWith(prefix)).sort((a,b)=>displayName(a).localeCompare(displayName(b)));
	const objects=[...new Set(available.map(objectName))].sort((a,b)=>a.localeCompare(b));
  const panel=canvas.closest('.panel');
  let select=panel.querySelector('.series-filter');
  if (!select) {
    select=document.createElement('select'); select.className='series-filter'; select.setAttribute('aria-label','选择显示对象');
    panel.insertBefore(select,canvas);
    select.addEventListener('change',()=>{
	  const selectedName=select.value,group=filterGroup(canvas);
      document.querySelectorAll('canvas[data-prefix]').forEach(target=>{
        if(filterGroup(target)!==group)return;
		target._selectedObject=selectedName;
		const targetSelect=target.closest('.panel').querySelector('.series-filter');if(targetSelect&&[...targetSelect.options].some(option=>option.value===selectedName))targetSelect.value=selectedName;
        const state=target._chartState;if(state){target._hover=null;draw(target,state.data,seriesFor(target,state.data),state.unit)}
      });
    });
  }
	const selected=canvas._selectedObject||'';
	const signature=objects.join('\n');
  if(select.dataset.signature!==signature){
    select.dataset.signature=signature;
	select.replaceChildren(new Option('全部对象',''),...objects.map(name=>new Option(name,name)));
  }
	if(selected&&objects.includes(selected)){select.value=selected}else{canvas._selectedObject='';select.value=''}
}

function renderDashboard(data) {
	if(!data)return;
	const {times,series,from,to,storage_enabled,storage_error}=data,lastIndex=times.length-1,seconds=document.querySelector('#range').value;
	document.querySelector('#cpuNow').textContent=fmt(series.cpu?.[lastIndex],'%');
	document.querySelector('#memoryNow').textContent=fmt(series.memory?.[lastIndex],'%');
	document.querySelector('#loadNow').textContent=fmt(series.load1?.[lastIndex],'');
	document.querySelector('#sampleNow').textContent=times.length+' 个样本';
	document.querySelectorAll('.dashboard-view:not(.hidden) canvas').forEach(el=>{el._rangeFrom=from;el._rangeTo=to;bindHover(el);updateSeriesFilter(el,data);draw(el,data,seriesFor(el,data),el.dataset.unit)});
	const notice=document.querySelector('#notice');
	if(storage_error){notice.textContent='SQLite 历史数据不可用：'+storage_error;notice.classList.remove('hidden')}
	else if(!storage_enabled&&Number(seconds)>60){notice.textContent='SQLite 历史存储未启用，当前只能显示内存中的最近 1 分钟数据。请在配置中启用 SQLite。';notice.classList.remove('hidden')}
	else{notice.classList.add('hidden')}
}

async function load() {
	if(loadController)loadController.abort();
	loadController=new AbortController();
	try {
		const seconds=document.querySelector('#range').value;
		const r=await fetch('/api/dashboard/history?seconds='+seconds,{cache:'no-store',signal:loadController.signal});
		if(!r.ok){const body=(await r.text()).trim();throw new Error('HTTP '+r.status+(body?'：'+body:''))}
		const contentType=r.headers.get('content-type')||'';
		if(!contentType.includes('application/json')){const body=(await r.text()).slice(0,200);throw new Error('接口返回了非 JSON 数据：'+body)}
		lastDashboardData=await r.json();renderDashboard(lastDashboardData);
	} catch(e) {
		if(e.name==='AbortError')return;
		const n=document.querySelector('#notice'); n.textContent='Dashboard 数据加载失败：'+e.message; n.classList.remove('hidden');
	}
}

function schedule(){clearInterval(timer);const seconds=Number(document.querySelector('#refresh').value);if(seconds)timer=setInterval(load,seconds*1000)}
function formatBytes(value){return fmt(Number(value)||0,'bytes')}
async function loadSettings(){const r=await fetch('/api/dashboard/config',{cache:'no-store'});if(!r.ok)throw new Error(await r.text());const s=await r.json();document.querySelector('#sqliteEnabled').checked=!!s.enabled;document.querySelector('#maxDatabaseMiB').value=Math.round((Number(s.max_database_bytes)||2147483648)/1048576);document.querySelector('#databaseDir').textContent=s.directory;document.querySelector('#databaseFile').textContent=s.database;document.querySelector('#databaseSize').textContent=formatBytes(s.size_bytes);document.querySelector('#prometheusRegisterURL').value=s.prometheus_register_url||'';document.querySelector('#businessServices').value=(s.business_services||[]).join('\n');const m=document.querySelector('#settingsMessage');m.textContent=s.last_error||'';m.classList.toggle('hidden',!s.last_error)}
function closeSettings(){document.querySelector('#settingsModal').classList.add('hidden')}
document.querySelector('#openSettings').onclick=async()=>{document.querySelector('#settingsModal').classList.remove('hidden');try{await loadSettings()}catch(e){const m=document.querySelector('#settingsMessage');m.textContent=e.message;m.classList.remove('hidden')}};
document.querySelector('#closeSettings').onclick=closeSettings;document.querySelector('#cancelSettings').onclick=closeSettings;document.querySelector('[data-close-settings]').onclick=closeSettings;
function configLines(id){return document.querySelector(id).value.split(/\r?\n/).map(x=>x.trim()).filter(Boolean)}
document.querySelector('#saveSettings').onclick=async()=>{const button=document.querySelector('#saveSettings');button.disabled=true;try{const business_services=configLines('#businessServices'),maxDatabaseMiB=Number(document.querySelector('#maxDatabaseMiB').value);if(business_services.length>10)throw new Error('最多只能配置 10 个业务');if(!Number.isFinite(maxDatabaseMiB)||maxDatabaseMiB<16||maxDatabaseMiB>1048576)throw new Error('数据库最大容量必须在 16 MiB 到 1 TiB 之间');const body={sqlite_enabled:document.querySelector('#sqliteEnabled').checked,max_database_bytes:Math.round(maxDatabaseMiB*1048576),prometheus_register_url:document.querySelector('#prometheusRegisterURL').value.trim(),business_services};const r=await fetch('/api/dashboard/config',{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)});if(!r.ok)throw new Error(await r.text());await loadSettings();setTimeout(closeSettings,300)}catch(e){const m=document.querySelector('#settingsMessage');m.textContent=e.message;m.classList.remove('hidden')}finally{button.disabled=false}};
document.querySelectorAll('[data-dashboard]').forEach(button=>button.onclick=()=>{document.querySelectorAll('[data-dashboard]').forEach(x=>x.classList.toggle('active',x===button));document.querySelectorAll('[data-dashboard-view]').forEach(x=>x.classList.toggle('hidden',x.dataset.dashboardView!==button.dataset.dashboard));lastDashboardData?renderDashboard(lastDashboardData):load()});
document.querySelector('#refreshNow').onclick=load;document.querySelector('#range').onchange=load;document.querySelector('#refresh').onchange=schedule;
window.addEventListener('resize',()=>renderDashboard(lastDashboardData));load();schedule();
