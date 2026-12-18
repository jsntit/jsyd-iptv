'use strict';
'require view';
'require form';
'require rpc';
'require uci';
'require ui';
'require poll';

var callStatus = rpc.declare({
	object: 'luci.jsyd_iptv',
	method: 'status',
	expect: {}
});

var callGenerate = rpc.declare({
	object: 'luci.jsyd_iptv',
	method: 'generate',
	params: [ 'action' ],
	expect: {}
});

var callStop = rpc.declare({
	object: 'luci.jsyd_iptv',
	method: 'stop',
	expect: {}
});

var callRestartService = rpc.declare({
	object: 'luci.jsyd_iptv',
	method: 'restart_service',
	expect: {}
});

var callClearCache = rpc.declare({
	object: 'luci.jsyd_iptv',
	method: 'clear_cache',
	expect: {}
});

var callListFiles = rpc.declare({
	object: 'luci.jsyd_iptv',
	method: 'list_files',
	expect: {}
});

var callPreviewFile = rpc.declare({
	object: 'luci.jsyd_iptv',
	method: 'preview_file',
	params: [ 'name', 'lines' ],
	expect: {}
});

var callLog = rpc.declare({
	object: 'luci.jsyd_iptv',
	method: 'log',
	params: [ 'lines' ],
	expect: {}
});

var FORBIDDEN_OUT_DIRS = {
	'/': true, '/www': true, '/etc': true, '/usr': true, '/var': true,
	'/tmp': true, '/bin': true, '/sbin': true, '/lib': true, '/root': true,
	'/dev': true, '/proc': true, '/sys': true, '/overlay': true, '/rom': true
};

function formatBytes(n) {
	if (!n || n <= 0) return '0 B';
	if (n < 1024) return n + ' B';
	if (n < 1048576) return (n / 1024).toFixed(1) + ' KB';
	return (n / 1048576).toFixed(2) + ' MB';
}

function formatTime(ts) {
	if (!ts) return '-';
	var d = new Date(ts * 1000);
	var p = function(v) { return v < 10 ? '0' + v : '' + v; };
	return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' +
		p(d.getHours()) + ':' + p(d.getMinutes()) + ':' + p(d.getSeconds());
}

function copyText(text, label) {
	if (navigator.clipboard && window.isSecureContext) {
		navigator.clipboard.writeText(text).then(function() {
			ui.addNotification(null, E('p', _('已复制到剪贴板：') + (label || text)), 'info');
		});
		return;
	}
	var ta = document.createElement('textarea');
	ta.value = text;
	ta.style.position = 'fixed';
	ta.style.opacity = '0';
	document.body.appendChild(ta);
	ta.focus();
	ta.select();
	try {
		document.execCommand('copy');
		ui.addNotification(null, E('p', _('已复制到剪贴板：') + (label || text)), 'info');
	} catch (e) {
		ui.addNotification(null, E('p', _('复制失败，请手动复制。')), 'warning');
	}
	document.body.removeChild(ta);
}

return view.extend({
	activePreview: 'fongmi.m3u',
	wasGenerating: false,
	lastAction: 'once',
	lastPreviewText: '',
	lastStatusSig: '',
	lastFilesSig: '',
	idlePollTicks: 0,

	load: function() {
		return Promise.all([
			uci.load('jsyd-iptv'),
			callStatus(),
			callListFiles(),
			callPreviewFile('fongmi.m3u', 200)
		]);
	},

	renderStatusCard: function(st) {
		var meta = st && st.meta ? st.meta : null;
		var stateBadge;
		if (!st || !st.bin_exists) {
			stateBadge = E('span', { 'style': 'color:#c0392b;font-weight:bold' }, _('缺少可执行文件 /usr/bin/jsyd-iptv'));
		} else if (st.generating) {
			stateBadge = E('span', { 'style': 'color:#e67e22;font-weight:bold' },
				st.generating_action === 'test-cdn'
					? _('正在测速 CDN 池...')
					: _('正在抓取频道并生成直播源与节目单...'));
		} else if (st.mode === 'server') {
			stateBadge = st.daemon_running
				? E('span', { 'style': 'color:#27ae60;font-weight:bold' }, _('内置 HTTP 服务运行中') + ' (' + (st.bind || '0.0.0.0') + ':' + st.port + ')')
				: E('span', { 'style': 'color:#7f8c8d;font-weight:bold' },
					st.enabled ? _('内置 HTTP 服务未运行') : _('内置 HTTP 服务未启用（可勾选下方「启用自动更新 / 服务」）'));
		} else {
			if (meta) {
				stateBadge = E('span', { 'style': 'color:#27ae60;font-weight:bold' },
					st.enabled ? _('静态托管就绪（复用 uhttpd · 已启用定时）') : _('静态托管就绪（复用 uhttpd · 仅手动更新）'));
			} else {
				stateBadge = E('span', { 'style': 'color:#7f8c8d;font-weight:bold' }, _('尚未生成（请点击「立即生成 / 更新」）'));
			}
		}

		var rows = [
			[ _('当前状态'), stateBadge ],
			[ _('运行模式'), st.mode === 'server' ? _('内置 HTTP 服务模式') : _('静态托管模式（--static / 复用 uhttpd）') ],
			[ _('对外访问前缀'), st.base_url ? E('a', { 'href': st.base_url + '/fongmi.m3u', 'target': '_blank' }, st.base_url) : '-' ],
			[ _('输出目录'), E('code', {}, st.out_dir || '/www/iptv') ],
			[ _('磁盘占用'), E('span', {}, [
				_('输出目录') + ' ', E('strong', {}, formatBytes(st.out_dir_bytes || 0)),
				' · ' + _('缓存目录') + ' ', E('strong', {}, formatBytes(st.data_dir_bytes || 0))
			]) ]
		];

		if (meta) {
			rows.push([
				_('生成概览'),
				E('span', {}, [
					E('strong', {}, String(meta.channels || 0)), ' ' + _('个频道') + ' · ',
					E('strong', {}, String(meta.groups || 0)), ' ' + _('个分组') + ' · ',
					_('支持回看') + ' ', E('strong', {}, String(meta.with_catchup || 0)), ' · ',
					_('本地台标') + ' ', E('strong', {}, String(meta.with_logo || 0))
				])
			]);
			rows.push([ _('节目单范围'), (meta.epg_span || '-') + '（' + (meta.epg_programs || 0) + ' ' + _('条节目') + '）' ]);
			rows.push([ _('优选 CDN'), E('code', {}, meta.cdn || '-') ]);
			rows.push([ _('最后更新时间'), meta.updated || '-' ]);
		}

		return E('table', { 'class': 'table' }, rows.map(function(r) {
			return E('tr', { 'class': 'tr' }, [
				E('td', { 'class': 'td left', 'style': 'width:26%;font-weight:600' }, r[0]),
				E('td', { 'class': 'td left' }, r[1])
			]);
		}));
	},

	renderFilesTable: function(fileRes) {
		var self = this;
		var files = (fileRes && fileRes.files) ? fileRes.files : [];
		var rows = [
			E('tr', { 'class': 'tr table-titles' }, [
				E('th', { 'class': 'th' }, _('文件名')),
				E('th', { 'class': 'th' }, _('用途说明')),
				E('th', { 'class': 'th' }, _('大小')),
				E('th', { 'class': 'th' }, _('修改时间')),
				E('th', { 'class': 'th' }, _('访问地址与操作'))
			])
		];

		files.forEach(function(f) {
			var actionNodes = [];
			if (f.exists) {
				actionNodes.push(E('a', {
					'class': 'cbi-button cbi-button-neutral',
					'href': f.url,
					'target': '_blank',
					'style': 'margin-right:6px'
				}, _('打开')));
				actionNodes.push(E('button', {
					'type': 'button',
					'class': 'cbi-button cbi-button-apply',
					'style': 'margin-right:6px',
					'click': function() { copyText(f.url, f.name); }
				}, _('复制链接')));
				if (f.previewable) {
					actionNodes.push(E('button', {
						'type': 'button',
						'class': 'cbi-button cbi-button-action',
						'click': function() { self.switchPreview(f.name); }
					}, _('预览内容')));
				}
			} else {
				actionNodes.push(E('span', { 'style': 'color:#999' }, _('未生成')));
			}

			rows.push(E('tr', { 'class': 'tr' }, [
				E('td', { 'class': 'td' }, E('code', {}, f.name)),
				E('td', { 'class': 'td' }, f.label || '-'),
				E('td', { 'class': 'td' }, f.exists ? formatBytes(f.size) : '-'),
				E('td', { 'class': 'td' }, f.exists ? formatTime(f.mtime) : '-'),
				E('td', { 'class': 'td' }, [
					f.exists ? E('div', { 'style': 'margin-bottom:4px;word-break:break-all;font-size:12px;color:#555' }, f.url) : '',
					E('div', {}, actionNodes)
				])
			]));
		});

		return E('table', { 'class': 'table' }, rows);
	},

	switchPreview: function(target, silent) {
		var self = this;
		this.activePreview = target;
		var tabs = document.querySelectorAll('#jsyd-preview-tabs button[data-target]');
		for (var i = 0; i < tabs.length; i++) {
			var btn = tabs[i];
			if (btn.getAttribute('data-target') === target) {
				btn.className = 'cbi-button cbi-button-action';
			} else {
				btn.className = 'cbi-button cbi-button-neutral';
			}
		}

		var metaEl = document.getElementById('jsyd-preview-meta');
		var preEl = document.getElementById('jsyd-preview-box');
		if (metaEl && !silent)
			metaEl.textContent = _('正在加载 ') + (target === '__log__' ? _('运行日志') : target) + '...';

		var prom = (target === '__log__')
			? callLog(150)
			: callPreviewFile(target, 200);

		return prom.then(function(res) {
			if (!preEl || !metaEl) return;
			if (self.activePreview !== target) return;
			if (!res || !res.exists) {
				self.lastPreviewText = '';
				metaEl.textContent = (target === '__log__') ? _('暂无运行日志。') : (_('文件尚未生成：') + target);
				preEl.textContent = (target === '__log__')
					? _('点击上方「立即生成 / 更新」即可启动 Go 程序并在此实时查看日志。')
					: _('点击上方「立即生成 / 更新」按钮，生成完成后将自动在此显示 M3U 等文件内容。');
				return;
			}
			var content = res.content || '';
			self.lastPreviewText = content;
			var info = (target === '__log__' ? _('运行日志') : res.name) +
				' · ' + formatBytes(res.total_bytes || 0);
			if (res.shown_lines) info += ' · ' + _('显示前 ') + res.shown_lines + ' ' + _('行');
			if (res.truncated) info += '（' + _('已截断，点上方「打开」查看完整文件') + '）';
			metaEl.textContent = info;
			if (preEl.textContent !== content) {
				preEl.textContent = content;
				if (target === '__log__') {
					preEl.scrollTop = preEl.scrollHeight;
				}
			}
		});
	},

	updateActionButtons: function(st) {
		var busy = !!(st && st.generating);
		var action = (st && st.generating_action) || this.lastAction;
		var genBtn = document.getElementById('jsyd-btn-generate');
		var cdnBtn = document.getElementById('jsyd-btn-cdn');
		var stopBtn = document.getElementById('jsyd-btn-stop');
		var restartBtn = document.getElementById('jsyd-btn-restart');

		if (genBtn) {
			genBtn.disabled = busy;
			genBtn.textContent = (busy && action !== 'test-cdn') ? _('正在生成...') : _('立即生成 / 更新');
		}
		if (cdnBtn) {
			cdnBtn.disabled = busy;
			cdnBtn.textContent = (busy && action === 'test-cdn') ? _('正在测速...') : _('仅测速 CDN');
		}
		if (stopBtn) {
			stopBtn.style.display = busy ? '' : 'none';
		}
		if (restartBtn) {
			restartBtn.style.display = (st && st.mode === 'server' && st.enabled) ? '' : 'none';
		}
	},

	refreshAll: function(force) {
		var self = this;
		if (!force && !this.wasGenerating) {
			this.idlePollTicks++;
			if (this.idlePollTicks < 5) {
				return Promise.resolve();
			}
		}
		this.idlePollTicks = 0;

		return Promise.all([ callStatus(), callListFiles() ]).then(function(results) {
			var st = results[0] || {};
			var files = results[1] || {};

			var stSig = JSON.stringify(st);
			if (force || stSig !== self.lastStatusSig) {
				self.lastStatusSig = stSig;
				var statusWrap = document.getElementById('jsyd-status-wrap');
				if (statusWrap) {
					statusWrap.innerHTML = '';
					statusWrap.appendChild(self.renderStatusCard(st));
				}
			}

			var filesSig = JSON.stringify(files);
			if (force || filesSig !== self.lastFilesSig) {
				self.lastFilesSig = filesSig;
				var filesWrap = document.getElementById('jsyd-files-wrap');
				if (filesWrap) {
					filesWrap.innerHTML = '';
					filesWrap.appendChild(self.renderFilesTable(files));
				}
			}

			self.updateActionButtons(st);

			if (st.generating) {
				if (st.generating_action)
					self.lastAction = st.generating_action;
				if (!self.wasGenerating) {
					self.wasGenerating = true;
					self.switchPreview('__log__', true);
				} else if (self.activePreview === '__log__') {
					self.switchPreview('__log__', true);
				}
			} else if (self.wasGenerating) {
				self.wasGenerating = false;
				if (self.lastAction === 'test-cdn') {
					ui.addNotification(null, E('p', _('CDN 测速完成！结果已写入运行日志与 cdn.txt 缓存。')), 'info');
					self.switchPreview('__log__', true);
				} else {
					ui.addNotification(null, E('p', _('生成完成！下方产物列表与预览内容已自动刷新。')), 'info');
					self.switchPreview('fongmi.m3u', true);
				}
			}
		});
	},

	triggerAction: function(action) {
		var self = this;
		return callGenerate(action).then(function(res) {
			if (res && res.started) {
				self.wasGenerating = true;
				self.lastAction = action;
				ui.addNotification(null, E('p', action === 'test-cdn'
					? _('已在后台启动 CDN 测速，下方将实时显示日志...')
					: _('已在后台启动直播源与节目单生成，下方将实时显示日志...')), 'info');
				self.switchPreview('__log__');
				self.refreshAll(true);
			} else {
				ui.addNotification(null, E('p', (res && res.message) || _('启动任务失败')), 'warning');
			}
		});
	},

	triggerStop: function() {
		var self = this;
		return callStop().then(function() {
			ui.addNotification(null, E('p', _('已发送停止信号，任务将在数秒内退出并释放锁。')), 'info');
			window.setTimeout(function() { self.refreshAll(true); }, 1000);
		});
	},

	triggerRestart: function() {
		var self = this;
		return callRestartService().then(function() {
			ui.addNotification(null, E('p', _('已重载 / 重启 jsyd-iptv 服务。')), 'info');
			window.setTimeout(function() { self.refreshAll(true); }, 1500);
		});
	},

	triggerClearCache: function() {
		var self = this;
		if (!confirm(_('确认清除 CDN 测速缓存（cdn.txt）？下次生成时将自动重新测速优选 CDN。')))
			return;
		return callClearCache().then(function(res) {
			ui.addNotification(null, E('p', (res && res.existed)
				? _('已清除 CDN 测速缓存，下次生成将重新测速。')
				: _('当前无 CDN 测速缓存文件。')), 'info');
			self.refreshAll(true);
		});
	},

	render: function(data) {
		var self = this;
		var st = data[1] || {};
		var fileRes = data[2] || {};
		var initPreview = data[3] || {};

		this.lastStatusSig = JSON.stringify(st);
		this.lastFilesSig = JSON.stringify(fileRes);
		this.wasGenerating = !!st.generating;
		if (st.generating_action)
			this.lastAction = st.generating_action;

		var previewTabs = [
			{ id: 'fongmi.m3u',  label: 'fongmi.m3u' },
			{ id: 'diyp.txt',    label: 'diyp.txt' },
			{ id: 'fongmi.json', label: 'fongmi.json' },
			{ id: 'tvbox.json',  label: 'tvbox.json' },
			{ id: '.meta.json',  label: '.meta.json' },
			{ id: 'epg.xml',     label: 'epg.xml' },
			{ id: '__log__',     label: _('运行日志') }
		];

		this.lastPreviewText = initPreview.content || '';
		var initMetaText = initPreview.exists
			? ('fongmi.m3u · ' + formatBytes(initPreview.total_bytes || 0) +
				(initPreview.shown_lines ? (' · ' + _('显示前 ') + initPreview.shown_lines + ' ' + _('行')) : '') +
				(initPreview.truncated ? ('（' + _('已截断，点上方「打开」查看完整文件') + '）') : ''))
			: (_('文件尚未生成：') + 'fongmi.m3u');

		var dashboard = E('div', { 'class': 'cbi-map' }, [
			E('h2', {}, _('江苏移动 IPTV')),
			E('div', { 'class': 'cbi-map-descr' },
				_('调用 jsyd-iptv（Go）抓取频道、本地化台标与 8 天节目单，生成 M3U / DIYP / FongMi / TVBox 源，并在页面内直接查看与复制。')),

			E('div', { 'class': 'cbi-section' }, [
				E('h3', {}, _('运行状态与快捷操作')),
				E('div', { 'style': 'margin:0 0 12px 0;display:flex;flex-wrap:wrap;gap:8px' }, [
					E('button', {
						'id': 'jsyd-btn-generate',
						'type': 'button',
						'class': 'cbi-button cbi-button-apply',
						'disabled': st.generating ? 'disabled' : null,
						'click': function() { self.triggerAction('once'); }
					}, (st.generating && st.generating_action !== 'test-cdn') ? _('正在生成...') : _('立即生成 / 更新')),
					E('button', {
						'id': 'jsyd-btn-cdn',
						'type': 'button',
						'class': 'cbi-button cbi-button-action',
						'disabled': st.generating ? 'disabled' : null,
						'click': function() { self.triggerAction('test-cdn'); }
					}, (st.generating && st.generating_action === 'test-cdn') ? _('正在测速...') : _('仅测速 CDN')),
					E('button', {
						'id': 'jsyd-btn-stop',
						'type': 'button',
						'class': 'cbi-button cbi-button-negative',
						'style': st.generating ? '' : 'display:none',
						'click': function() { self.triggerStop(); }
					}, _('停止任务')),
					E('button', {
						'id': 'jsyd-btn-restart',
						'type': 'button',
						'class': 'cbi-button cbi-button-neutral',
						'style': (st.mode === 'server' && st.enabled) ? '' : 'display:none',
						'click': function() { self.triggerRestart(); }
					}, _('重启服务')),
					E('button', {
						'type': 'button',
						'class': 'cbi-button cbi-button-neutral',
						'click': function() { self.triggerClearCache(); }
					}, _('清除 CDN 缓存')),
					E('button', {
						'type': 'button',
						'class': 'cbi-button cbi-button-neutral',
						'click': function() { self.refreshAll(true).then(function() { self.switchPreview(self.activePreview); }); }
					}, _('刷新'))
				]),
				E('div', { 'id': 'jsyd-status-wrap' }, this.renderStatusCard(st))
			]),

			E('div', { 'class': 'cbi-section' }, [
				E('h3', {}, _('生成产物与访问地址')),
				E('div', { 'id': 'jsyd-files-wrap' }, this.renderFilesTable(fileRes))
			]),

			E('div', { 'class': 'cbi-section' }, [
				E('h3', {}, _('生成内容在线预览')),
				E('div', {
					'id': 'jsyd-preview-tabs',
					'style': 'display:flex;flex-wrap:wrap;gap:6px;margin-bottom:8px;align-items:center'
				}, previewTabs.map(function(t) {
					return E('button', {
						'type': 'button',
						'data-target': t.id,
						'class': t.id === 'fongmi.m3u' ? 'cbi-button cbi-button-action' : 'cbi-button cbi-button-neutral',
						'click': function() { self.switchPreview(t.id); }
					}, t.label);
				}).concat([
					E('button', {
						'type': 'button',
						'class': 'cbi-button cbi-button-positive',
						'style': 'margin-left:auto',
						'click': function() {
							if (self.lastPreviewText)
								copyText(self.lastPreviewText, self.activePreview);
						}
					}, _('复制内容'))
				])),
				E('div', {
					'id': 'jsyd-preview-meta',
					'style': 'font-size:12px;color:#666;margin-bottom:6px'
				}, initMetaText),
				E('pre', {
					'id': 'jsyd-preview-box',
					'style': 'max-height:420px;overflow:auto;padding:12px;background:#1e1e1e;color:#e6e6e6;border-radius:4px;font-size:12px;line-height:1.45;white-space:pre;margin:0'
				}, initPreview.exists
					? (initPreview.content || '')
					: _('点击上方「立即生成 / 更新」按钮，生成完成后将自动在此显示 M3U 等文件内容。'))
			])
		]);

		var m = new form.Map('jsyd-iptv', _('参数配置'),
			_('保存并应用后会写入 /etc/config/jsyd-iptv 并自动重载定时任务或服务；静态模式下修改地市/附加选项后请再点一次「立即生成 / 更新」刷新产物。'));

		var s = m.section(form.NamedSection, 'main', 'jsyd_iptv', _('生成器设置'));
		s.addremove = false;

		var o;

		o = s.option(form.Flag, 'enabled', _('启用自动更新 / 服务'),
			_('默认关闭（可仅通过上方按钮按需手动生成）。开启后：静态模式写入 cron 定时任务（零常驻内存）；服务模式由 procd 守护运行。'));
		o.rmempty = false;
		o.default = '0';

		o = s.option(form.ListValue, 'mode', _('运行模式'));
		o.value('static', _('静态托管模式（--static，复用路由器 uhttpd，零常驻内存）'));
		o.value('server', _('内置 HTTP 服务模式（procd 常驻，支持 /epg.php 与 DIYP 回看中转）'));
		o.default = 'static';
		o.rmempty = false;

		o = s.option(form.ListValue, 'city', _('本地组归属地市（--city）'));
		var cities = [
			['320600', '南通 (320600)'], ['320100', '南京 (320100)'], ['320200', '无锡 (320200)'],
			['320300', '徐州 (320300)'], ['320400', '常州 (320400)'], ['320500', '苏州 (320500)'],
			['320700', '连云港 (320700)'], ['320800', '淮安 (320800)'], ['320900', '盐城 (320900)'],
			['321000', '扬州 (321000)'], ['321100', '镇江 (321100)'], ['321200', '泰州 (321200)'],
			['321300', '宿迁 (321300)']
		];
		cities.forEach(function(c) { o.value(c[0], c[1]); });
		o.default = '320600';
		o.rmempty = false;

		o = s.option(form.Value, 'out_dir', _('输出目录（--out）'),
			_('必须为独立子目录（禁止填 /www 或系统根目录）。静态精简模式约占 10 MB（开启下方 --epg-gzip 后仅约 2.5 MB）；设为 /tmp/iptv 可实现零闪存磨损（启用自动更新时重启会自动软链并补生成）。'));
		o.default = '/www/iptv';
		o.rmempty = false;
		o.validate = function(section_id, value) {
			var v = (value || '').trim().replace(/\/+$/, '') || '/';
			if (v.charAt(0) !== '/')
				return _('请输入绝对路径（例如 /www/iptv）');
			if (FORBIDDEN_OUT_DIRS[v])
				return _('禁止设为系统根目录（' + v + '），请使用独立子目录如 /www/iptv');
			return true;
		};

		o = s.option(form.Value, 'data_dir', _('数据与缓存目录（--data-dir）'),
			_('存放 cdn.txt 测速缓存与服务模式台标；默认 /usr/lib/jsyd-iptv（持久保存在 overlay，重启不丢失）。'));
		o.default = '/usr/lib/jsyd-iptv';
		o.rmempty = false;

		o = s.option(form.Value, 'base_url', _('对外访问前缀（--base-url）'),
			_('留空自动按路由器 LAN IP 拼接（如 http://192.168.1.1/iptv）。'));
		o.placeholder = 'http://192.168.1.1/iptv';

		o = s.option(form.Value, 'bind', _('HTTP 监听地址（--bind）'),
			_('留空自动绑定路由器内网 LAN IP（不暴露 WAN 口，推荐）；多网段全接口监听可手动填 0.0.0.0。'));
		o.datatype = 'ipaddr';
		o.placeholder = _('留空自动绑定路由器 LAN IP');
		o.depends('mode', 'server');

		o = s.option(form.Value, 'port', _('HTTP 监听端口（--port）'),
			_('避免与 uhttpd 的 80/443 端口冲突。'));
		o.datatype = 'port';
		o.default = '12123';
		o.depends('mode', 'server');

		o = s.option(form.Value, 'schedule', _('每日定时更新时间（--schedule）'),
			_('24 小时制，例如 03:30 或 03:30,15:30；填 off 关闭自动定时。'));
		o.default = '03:30';
		o.rmempty = false;

		o = s.option(form.Flag, 'extra', _('纳入 25 个额外轮播频道（--extra）'));
		o.default = '0';
		o.rmempty = false;

		o = s.option(form.Flag, 'multicast', _('额外写入组播线路（--multicast）'));
		o.default = '0';
		o.rmempty = false;

		o = s.option(form.Flag, 'split_epg', _('额外拆分按台 EPG JSON（--split-epg）'),
			_('默认关闭（静态模式仅生成 epg.xml / epg.xml.gz，省约 26 MB 与 2200+ 小文件）；仅定制客户端直读 /epg/<id>/<日期>.json 时开启。'));
		o.default = '0';
		o.rmempty = false;

		o = s.option(form.Flag, 'epg_gzip', _('仅保留 gzip 节目单（--epg-gzip）'),
			_('跳过落盘约 8 MB 的明文 epg.xml，将 M3U/JSON 的节目单地址直接指向 epg.xml.gz（总占用降至约 2.5 MB，FongMi / TVBox / 影视仓 / TiviMate / Kodi 原生支持）。'));
		o.default = '0';
		o.rmempty = false;

		o = s.option(form.Value, 'epg_cache_days', _('EPG 内存缓存天数（--epg-cache-days）'),
			_('仅内置服务模式生效：0=纯读盘，2=低内存默认，8=全量缓存。'));
		o.datatype = 'range(0,8)';
		o.default = '2';
		o.depends('mode', 'server');

		poll.add(function() {
			return self.refreshAll(false);
		}, 3);

		return m.render().then(function(formNode) {
			return E('div', {}, [ dashboard, formNode ]);
		});
	}
});
