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
			ui.addNotification(null, E('p', _('Copied to clipboard: ') + (label || text)), 'info');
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
		ui.addNotification(null, E('p', _('Copied to clipboard: ') + (label || text)), 'info');
	} catch (e) {
		ui.addNotification(null, E('p', _('Copy failed, please copy manually.')), 'warning');
	}
	document.body.removeChild(ta);
}

return view.extend({
	activePreview: 'fongmi.m3u',
	wasGenerating: false,
	lastPreviewText: '',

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
			stateBadge = E('span', { 'style': 'color:#c0392b;font-weight:bold' }, _('Binary /usr/bin/jsyd-iptv missing'));
		} else if (st.generating) {
			stateBadge = E('span', { 'style': 'color:#e67e22;font-weight:bold' }, _('Generating playlist & EPG...'));
		} else if (st.mode === 'server') {
			stateBadge = st.daemon_running
				? E('span', { 'style': 'color:#27ae60;font-weight:bold' }, _('HTTP Server Running') + ' (:' + st.port + ')')
				: E('span', { 'style': 'color:#7f8c8d;font-weight:bold' }, _('HTTP Server Stopped'));
		} else {
			stateBadge = meta
				? E('span', { 'style': 'color:#27ae60;font-weight:bold' }, _('Static Mode Ready (uhttpd)'))
				: E('span', { 'style': 'color:#7f8c8d;font-weight:bold' }, _('Not Generated Yet'));
		}

		var rows = [
			[ _('Status'), stateBadge ],
			[ _('Mode'), st.mode === 'server' ? _('Built-in HTTP Server') : _('Static Hosting (--static / uhttpd)') ],
			[ _('Access Prefix'), st.base_url ? E('a', { 'href': st.base_url + '/fongmi.m3u', 'target': '_blank' }, st.base_url) : '-' ],
			[ _('Output Directory'), E('code', {}, st.out_dir || '/www/iptv') ]
		];

		if (meta) {
			rows.push([
				_('Generated Summary'),
				E('span', {}, [
					E('strong', {}, String(meta.channels || 0)), ' ' + _('channels') + ' · ',
					E('strong', {}, String(meta.groups || 0)), ' ' + _('groups') + ' · ',
					_('Catchup') + ' ', E('strong', {}, String(meta.with_catchup || 0)), ' · ',
					_('Logos') + ' ', E('strong', {}, String(meta.with_logo || 0))
				])
			]);
			rows.push([ _('EPG Coverage'), (meta.epg_span || '-') + ' (' + (meta.epg_programs || 0) + ' ' + _('programs') + ')' ]);
			rows.push([ _('Selected CDN'), E('code', {}, meta.cdn || '-') ]);
			rows.push([ _('Last Updated'), meta.updated || '-' ]);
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
				E('th', { 'class': 'th' }, _('File')),
				E('th', { 'class': 'th' }, _('Description')),
				E('th', { 'class': 'th' }, _('Size')),
				E('th', { 'class': 'th' }, _('Updated')),
				E('th', { 'class': 'th' }, _('URL & Actions'))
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
				}, _('Open')));
				actionNodes.push(E('button', {
					'type': 'button',
					'class': 'cbi-button cbi-button-apply',
					'style': 'margin-right:6px',
					'click': function() { copyText(f.url, f.name); }
				}, _('Copy URL')));
				if (f.previewable) {
					actionNodes.push(E('button', {
						'type': 'button',
						'class': 'cbi-button cbi-button-action',
						'click': function() { self.switchPreview(f.name); }
					}, _('Preview')));
				}
			} else {
				actionNodes.push(E('span', { 'style': 'color:#999' }, _('Not generated')));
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

	switchPreview: function(target) {
		var self = this;
		this.activePreview = target;
		var tabs = document.querySelectorAll('#jsyd-preview-tabs button');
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
		if (metaEl) metaEl.textContent = _('Loading ') + target + '...';

		var prom = (target === '__log__')
			? callLog(150)
			: callPreviewFile(target, 200);

		return prom.then(function(res) {
			if (!preEl || !metaEl) return;
			if (!res || !res.exists) {
				self.lastPreviewText = '';
				metaEl.textContent = (target === '__log__') ? _('No log output yet.') : (_('File not generated yet: ') + target);
				preEl.textContent = (target === '__log__')
					? _('Click "Generate Now" above to run jsyd-iptv and view live output here.')
					: _('Click "Generate Now" above to generate M3U / EPG files.');
				return;
			}
			self.lastPreviewText = res.content || '';
			var info = (target === '__log__' ? _('Execution Log') : res.name) +
				' · ' + formatBytes(res.total_bytes || 0);
			if (res.shown_lines) info += ' · ' + _('Showing first ') + res.shown_lines + ' ' + _('lines');
			if (res.truncated) info += ' (' + _('truncated') + ')';
			metaEl.textContent = info;
			preEl.textContent = res.content || '';
			if (target === '__log__') {
				preEl.scrollTop = preEl.scrollHeight;
			}
		});
	},

	refreshAll: function() {
		var self = this;
		return Promise.all([ callStatus(), callListFiles() ]).then(function(results) {
			var st = results[0] || {};
			var files = results[1] || {};

			var statusWrap = document.getElementById('jsyd-status-wrap');
			if (statusWrap) {
				statusWrap.innerHTML = '';
				statusWrap.appendChild(self.renderStatusCard(st));
			}

			var filesWrap = document.getElementById('jsyd-files-wrap');
			if (filesWrap) {
				filesWrap.innerHTML = '';
				filesWrap.appendChild(self.renderFilesTable(files));
			}

			var genBtn = document.getElementById('jsyd-btn-generate');
			if (genBtn) {
				genBtn.disabled = !!st.generating;
				genBtn.textContent = st.generating ? _('Generating...') : _('Generate Now');
			}

			if (st.generating) {
				self.wasGenerating = true;
				self.switchPreview('__log__');
			} else if (self.wasGenerating) {
				self.wasGenerating = false;
				ui.addNotification(null, E('p', _('Generation finished! Playlist files have been refreshed below.')), 'info');
				self.switchPreview('fongmi.m3u');
			}
		});
	},

	triggerAction: function(action) {
		var self = this;
		return callGenerate(action).then(function(res) {
			if (res && res.started) {
				self.wasGenerating = true;
				ui.addNotification(null, E('p', action === 'test-cdn'
					? _('Started CDN speed test in background...')
					: _('Started playlist & EPG generation in background...')), 'info');
				self.switchPreview('__log__');
				self.refreshAll();
			} else {
				ui.addNotification(null, E('p', (res && res.message) || _('Failed to start task')), 'warning');
			}
		});
	},

	render: function(data) {
		var self = this;
		var st = data[1] || {};
		var fileRes = data[2] || {};
		var initPreview = data[3] || {};

		// 1. Top dashboard & generated files viewer
		var previewTabs = [
			{ id: 'fongmi.m3u',  label: 'fongmi.m3u' },
			{ id: 'diyp.txt',    label: 'diyp.txt' },
			{ id: 'fongmi.json', label: 'fongmi.json' },
			{ id: 'tvbox.json',  label: 'tvbox.json' },
			{ id: '.meta.json',  label: '.meta.json' },
			{ id: 'epg.xml',     label: 'epg.xml' },
			{ id: '__log__',     label: _('Run Log') }
		];

		this.lastPreviewText = initPreview.content || '';
		var initMetaText = initPreview.exists
			? ('fongmi.m3u · ' + formatBytes(initPreview.total_bytes || 0) +
				(initPreview.shown_lines ? (' · ' + _('Showing first ') + initPreview.shown_lines + ' ' + _('lines')) : '') +
				(initPreview.truncated ? (' (' + _('truncated') + ')') : ''))
			: _('File not generated yet: fongmi.m3u');

		var dashboard = E('div', { 'class': 'cbi-map' }, [
			E('h2', {}, _('Jiangsu Mobile IPTV')),
			E('div', { 'class': 'cbi-map-descr' },
				_('Invoke jsyd-iptv (Go) to fetch channels, logos, and 8-day EPG, generate M3U / DIYP / FongMi / TVBox playlists, and inspect outputs directly.')),

			// Status + Actions
			E('div', { 'class': 'cbi-section' }, [
				E('h3', {}, _('Status & Quick Actions')),
				E('div', { 'style': 'margin:0 0 12px 0;display:flex;flex-wrap:wrap;gap:8px' }, [
					E('button', {
						'id': 'jsyd-btn-generate',
						'type': 'button',
						'class': 'cbi-button cbi-button-apply',
						'disabled': st.generating ? 'disabled' : null,
						'click': function() { self.triggerAction('once'); }
					}, st.generating ? _('Generating...') : _('Generate Now')),
					E('button', {
						'type': 'button',
						'class': 'cbi-button cbi-button-action',
						'click': function() { self.triggerAction('test-cdn'); }
					}, _('Test CDN Only')),
					E('button', {
						'type': 'button',
						'class': 'cbi-button cbi-button-neutral',
						'click': function() { self.refreshAll().then(function() { self.switchPreview(self.activePreview); }); }
					}, _('Refresh'))
				]),
				E('div', { 'id': 'jsyd-status-wrap' }, this.renderStatusCard(st))
			]),

			// Generated Files Table
			E('div', { 'class': 'cbi-section' }, [
				E('h3', {}, _('Generated Files & URLs')),
				E('div', { 'id': 'jsyd-files-wrap' }, this.renderFilesTable(fileRes))
			]),

			// Inline Content Preview
			E('div', { 'class': 'cbi-section' }, [
				E('h3', {}, _('Output Preview')),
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
					}, _('Copy Content'))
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
					: _('Click "Generate Now" above to generate M3U / EPG files.'))
			])
		]);

		// 2. UCI Settings Form
		var m = new form.Map('jsyd-iptv', _('Configuration'),
			_('Save & Apply updates /etc/config/jsyd-iptv and reloads cron / service automatically.'));

		var s = m.section(form.NamedSection, 'main', 'jsyd_iptv', _('Generator Settings'));
		s.addremove = false;

		var o;

		o = s.option(form.Flag, 'enabled', _('Enable Auto-Update / Service'),
			_('Static mode registers a cron job; Server mode runs jsyd-iptv as a procd service.'));
		o.rmempty = false;
		o.default = '1';

		o = s.option(form.ListValue, 'mode', _('Run Mode'));
		o.value('static', _('Static Hosting (--static, via router uhttpd, zero resident RAM)'));
		o.value('server', _('Built-in HTTP Server (procd daemon, supports /epg.php & DIYP catchup proxy)'));
		o.default = 'static';

		o = s.option(form.ListValue, 'city', _('Local City Group (--city)'));
		var cities = [
			['320600', '南通 (320600)'], ['320100', '南京 (320100)'], ['320200', '无锡 (320200)'],
			['320300', '徐州 (320300)'], ['320400', '常州 (320400)'], ['320500', '苏州 (320500)'],
			['320700', '连云港 (320700)'], ['320800', '淮安 (320800)'], ['320900', '盐城 (320900)'],
			['321000', '扬州 (321000)'], ['321100', '镇江 (321100)'], ['321200', '泰州 (321200)'],
			['321300', '宿迁 (321300)']
		];
		cities.forEach(function(c) { o.value(c[0], c[1]); });
		o.default = '320600';

		o = s.option(form.Value, 'out_dir', _('Output Directory (--out)'),
			_('In static mode, keep under /www/ (e.g. /www/iptv) so uhttpd serves http://<router-ip>/iptv/.'));
		o.default = '/www/iptv';
		o.rmempty = false;

		o = s.option(form.Value, 'data_dir', _('Data / Cache Directory (--data-dir)'),
			_('Stores cdn.txt speed-test cache (and logo/ in server mode).'));
		o.default = '/var/lib/jsyd-iptv';
		o.rmempty = false;

		o = s.option(form.Value, 'base_url', _('External Base URL (--base-url)'),
			_('Optional. Leave empty to auto-detect from router LAN IP (e.g. http://192.168.1.1/iptv).'));
		o.placeholder = 'http://192.168.1.1/iptv';

		o = s.option(form.Value, 'port', _('HTTP Listen Port (--port)'));
		o.datatype = 'port';
		o.default = '12123';
		o.depends('mode', 'server');

		o = s.option(form.Value, 'schedule', _('Daily Schedule (--schedule)'),
			_('24-hour format, e.g. 03:30 or 03:30,15:30; enter off to disable automatic schedule.'));
		o.default = '03:30';

		o = s.option(form.Flag, 'extra', _('Include 25 Extra Carousel Channels (--extra)'));
		o.default = '0';

		o = s.option(form.Flag, 'multicast', _('Include Multicast Streams (--multicast)'));
		o.default = '0';

		o = s.option(form.Flag, 'split_epg', _('Split Per-Channel EPG JSON (--split-epg)'),
			_('Automatically enabled in static mode.'));
		o.default = '0';

		o = s.option(form.Value, 'epg_cache_days', _('EPG Memory Cache Days (--epg-cache-days)'),
			_('Server mode only: 0 = disk only, 2 = low-memory default, 8 = full cache.'));
		o.datatype = 'range(0,8)';
		o.default = '2';
		o.depends('mode', 'server');

		poll.add(function() {
			return self.refreshAll();
		}, 3);

		return m.render().then(function(formNode) {
			return E('div', {}, [ dashboard, formNode ]);
		});
	}
});
