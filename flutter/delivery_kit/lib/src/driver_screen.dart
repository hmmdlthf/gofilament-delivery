import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:gofilament_admin/gofilament_admin.dart';
import 'package:image_picker/image_picker.dart';

import 'api.dart';
import 'signature_pad.dart';

/// Takes the photo of a delivery, small enough to send over mobile data.
/// Replace it in tests.
Future<Uint8List?> Function() takeProofPhoto = _takeProofPhoto;

Future<Uint8List?> _takeProofPhoto() async {
  final x = await ImagePicker().pickImage(
    source: ImageSource.camera,
    maxWidth: 1280,
    maxHeight: 1280,
    imageQuality: 75,
  );
  return x?.readAsBytes();
}

/// A driver's phone screen: one big card per delivery, with the address in
/// Maps, a call button, the money to collect and what to do with it; whether
/// they are on duty, what they have to hand in, and their history. It
/// refreshes itself every [every].
///
/// Set [standalone] when the screen is a page of its own rather than inside
/// the panel's shell: it then has a title bar and a way back.
class DriverScreen extends StatefulWidget {
  const DriverScreen({
    super.key,
    required this.api,
    this.standalone = false,
    this.every = const Duration(seconds: 20),
  });

  final AdminApi api;
  final bool standalone;
  final Duration every;

  @override
  State<DriverScreen> createState() => _DriverScreenState();
}

class _DriverScreenState extends State<DriverScreen> {
  late final DeliveryApi _api = DeliveryApi(widget.api);
  DriverHome? _home;
  String? _error;
  final Set<String> _busy = {};
  Timer? _timer;

  @override
  void initState() {
    super.initState();
    _load();
    _timer = Timer.periodic(widget.every, (_) {
      if (_busy.isEmpty) _load();
    });
  }

  @override
  void dispose() {
    _timer?.cancel();
    super.dispose();
  }

  Future<void> _load() async {
    final had = _home;
    try {
      final home = await _api.driver();
      // an answer or an action since then is newer
      if (mounted && (identical(_home, had))) _show(home);
    } on ApiException catch (e) {
      if (mounted) setState(() => _error = e.message);
    }
  }

  void _show(DriverHome home) {
    final before = _home;
    setState(() {
      _home = home;
      _error = null;
    });
    if (before == null) return;
    final known = {for (final j in before.jobs) j.id};
    final added = home.jobs.where((j) => j.open && !known.contains(j.id));
    if (added.isEmpty) return;
    HapticFeedback.vibrate();
    _say(
      added.length == 1
          ? tr('New delivery: {number}', {'number': added.first.number})
          : tr('{n} new deliveries', {'n': added.length}),
    );
  }

  void _say(String text) => ScaffoldMessenger.of(context)
    ..hideCurrentSnackBar()
    ..showSnackBar(SnackBar(content: Text(text)));

  /// Runs [call] for the job (or '' for the driver) and shows its answer.
  Future<void> _act(String id, Future<DriverHome> Function() call) async {
    if (_busy.contains(id)) return;
    setState(() => _busy.add(id));
    try {
      final home = await call();
      if (mounted) _show(home);
    } on ApiException catch (e) {
      if (mounted) _say(e.message);
    } finally {
      if (mounted) setState(() => _busy.remove(id));
    }
  }

  Future<void> _deliver(DeliveryJob j) async {
    switch (j.proof) {
      case 'photo':
        final photo = await takeProofPhoto();
        if (photo == null || !mounted) return;
        await _act(j.id, () => _api.delivered(j.id, image: photo));
      case 'signature':
        final signed = await showDialog<({Uint8List image, String receiver})>(
          context: context,
          builder: (_) => _SignatureDialog(job: j),
        );
        if (signed == null || !mounted) return;
        await _act(
          j.id,
          () => _api.delivered(
            j.id,
            image: signed.image,
            receiver: signed.receiver,
          ),
        );
      case 'code':
        final code = await _ask(
          title: tr('Delivery code'),
          label: tr('The 4 digits the customer was sent'),
          action: tr('Delivered'),
          digits: true,
        );
        if (code == null || !mounted) return;
        await _act(j.id, () => _api.delivered(j.id, code: code));
      default:
        await _act(j.id, () => _api.delivered(j.id));
    }
  }

  Future<void> _failed(DeliveryJob j) async {
    final reason = await _ask(
      title: tr("Couldn't deliver {number}", {'number': j.number}),
      label: tr('Why'),
      action: tr("Couldn't deliver"),
      choices: [
        tr('No one was there'),
        tr("They didn't answer the phone"),
        tr('Wrong address'),
        tr('They refused it'),
      ],
    );
    if (reason == null || !mounted) return;
    await _act(j.id, () => _api.failed(j.id, reason));
  }

  Future<void> _decline(DeliveryJob j) async {
    final reason = await _ask(
      title: tr('Decline {number}', {'number': j.number}),
      label: tr('Why'),
      action: tr('Decline'),
    );
    if (reason == null || !mounted) return;
    await _act(j.id, () => _api.decline(j.id, reason));
  }

  Future<String?> _ask({
    required String title,
    required String label,
    required String action,
    bool digits = false,
    List<String> choices = const [],
  }) =>
      showDialog<String>(
        context: context,
        builder: (_) => _AskDialog(
          title: title,
          label: label,
          action: action,
          digits: digits,
          choices: choices,
        ),
      );

  @override
  Widget build(BuildContext context) {
    final tabs = TabBar(
      tabs: [
        Tab(text: tr('Now')),
        Tab(text: tr('History')),
      ],
    );
    final body = TabBarView(
      // a swipe on a map or a signature must not change the tab
      physics: const NeverScrollableScrollPhysics(),
      children: [
        _now(),
        _History(api: _api),
      ],
    );
    return DefaultTabController(
      length: 2,
      child: Scaffold(
        appBar: widget.standalone
            ? AppBar(title: Text(tr('My deliveries')), bottom: tabs)
            : null,
        body: widget.standalone
            ? body
            : Column(
                children: [
                  tabs,
                  Expanded(child: body),
                ],
              ),
      ),
    );
  }

  Widget _now() {
    final theme = Theme.of(context);
    final home = _home;
    final open = home?.jobs.where((j) => j.open).toList() ?? const [];
    final done = home?.jobs.where((j) => !j.open).toList() ?? const [];
    return RefreshIndicator(
      onRefresh: _load,
      child: Align(
        alignment: Alignment.topCenter,
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 640),
          child: ListView(
            physics: const AlwaysScrollableScrollPhysics(),
            padding: const EdgeInsets.all(12),
            children: [
              if (_error != null)
                Padding(
                  padding: const EdgeInsets.only(bottom: 8),
                  child: Text(
                    _error!,
                    key: const Key('driver-error'),
                    style: TextStyle(color: theme.colorScheme.error),
                  ),
                ),
              if (home == null && _error == null)
                const Padding(
                  padding: EdgeInsets.all(32),
                  child: Center(child: CircularProgressIndicator()),
                ),
              if (home != null) ...[
                _duty(home),
                if (home.toHandIn > 0 || home.pay > 0) _money(home),
                const SizedBox(height: 8),
                if (open.isEmpty)
                  Padding(
                    padding: const EdgeInsets.symmetric(vertical: 40),
                    child: Column(
                      children: [
                        Icon(
                          Icons.delivery_dining,
                          size: 48,
                          color: theme.colorScheme.outline,
                        ),
                        const SizedBox(height: 8),
                        Text(
                          tr('Nothing to deliver right now'),
                          key: const Key('driver-empty'),
                          style: theme.textTheme.titleMedium,
                        ),
                      ],
                    ),
                  ),
                for (final j in open) _card(j),
                if (done.isNotEmpty) ...[
                  Padding(
                    padding: const EdgeInsets.only(top: 12, bottom: 4),
                    child: Text(
                      tr('Today'),
                      style: theme.textTheme.titleMedium?.copyWith(
                        fontWeight: FontWeight.w700,
                      ),
                    ),
                  ),
                  for (final j in done) DoneTile(job: j, api: _api),
                ],
              ],
            ],
          ),
        ),
      ),
    );
  }

  Widget _duty(DriverHome home) => Card(
        margin: EdgeInsets.zero,
        child: SwitchListTile(
          key: const Key('driver-duty'),
          value: home.onDuty,
          onChanged: _busy.contains('')
              ? null
              : (v) => _act('', () => _api.setDuty(v)),
          secondary: Icon(
            home.onDuty ? Icons.motorcycle : Icons.pause_circle_outline,
          ),
          title: Text(home.onDuty ? tr('On duty') : tr('Off duty')),
          subtitle: Text(
            home.onDuty
                ? tr('You can be given deliveries')
                : tr('Switch on when you can take deliveries'),
          ),
        ),
      );

  Widget _money(DriverHome home) {
    Widget box(String key, String label, int amount) => Expanded(
          child: Card(
            margin: const EdgeInsets.only(top: 8),
            child: Padding(
              padding: const EdgeInsets.all(12),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(label),
                  Text(
                    formatMoney(amount / 100, home.currency),
                    key: Key(key),
                    style: Theme.of(context)
                        .textTheme
                        .titleLarge
                        ?.copyWith(fontWeight: FontWeight.w700),
                  ),
                ],
              ),
            ),
          ),
        );
    return Row(
      children: [
        if (home.toHandIn > 0)
          box('driver-to-hand-in', tr('To hand in'), home.toHandIn),
        if (home.toHandIn > 0 && home.pay > 0) const SizedBox(width: 8),
        if (home.pay > 0) box('driver-pay', tr('Earned today'), home.pay),
      ],
    );
  }

  Widget _card(DeliveryJob j) {
    final theme = Theme.of(context);
    final busy = _busy.contains(j.id);
    final due = j.due;
    return Card(
      key: Key('driver-job-${j.id}'),
      margin: const EdgeInsets.only(top: 12),
      child: Padding(
        padding: const EdgeInsets.all(14),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Row(
              children: [
                Expanded(
                  child: Text(
                    j.shop.isEmpty ? j.number : '${j.shop} · ${j.number}',
                    style: theme.textTheme.bodyMedium?.copyWith(
                      color: theme.colorScheme.onSurfaceVariant,
                    ),
                  ),
                ),
                if (due != null || j.window.isNotEmpty)
                  Text(
                    j.window.isNotEmpty
                        ? j.window
                        : j.late
                            ? tr('Late, due {time}', {'time': clock(due!)})
                            : tr('By {time}', {'time': clock(due!)}),
                    style: TextStyle(
                      fontWeight: FontWeight.w700,
                      color: j.late ? theme.colorScheme.error : null,
                    ),
                  ),
              ],
            ),
            const SizedBox(height: 6),
            Text(
              j.customer,
              style: theme.textTheme.titleLarge?.copyWith(
                fontWeight: FontWeight.w700,
              ),
            ),
            if (j.address.isNotEmpty)
              Text(j.address, style: theme.textTheme.titleMedium),
            if (j.area.isNotEmpty) Text(j.area),
            if (j.pickupAddress.isNotEmpty && j.status != 'out')
              Padding(
                padding: const EdgeInsets.only(top: 6),
                child: Text(
                  tr('Collect from {place}', {'place': j.pickupAddress}),
                ),
              ),
            const SizedBox(height: 10),
            Text(
              j.collect > 0
                  ? tr('Collect {amount}', {'amount': j.money})
                  : tr('Paid, nothing to collect'),
              key: Key('driver-collect-${j.id}'),
              style: theme.textTheme.titleLarge?.copyWith(
                fontWeight: FontWeight.w800,
              ),
            ),
            if (j.items.isNotEmpty)
              Padding(
                padding: const EdgeInsets.only(top: 4),
                child: Text(j.items.join(', ')),
              ),
            if (j.note.isNotEmpty)
              Padding(
                padding: const EdgeInsets.only(top: 6),
                child: Text(
                  tr('Note: {note}', {'note': j.note}),
                  style: const TextStyle(fontWeight: FontWeight.w600),
                ),
              ),
            const SizedBox(height: 12),
            Row(
              children: [
                if (j.address.isNotEmpty)
                  Expanded(
                    child: OutlinedButton.icon(
                      key: Key('driver-map-${j.id}'),
                      onPressed: () => openLink(
                        'https://www.google.com/maps/dir/?api=1&destination=${Uri.encodeComponent(j.address)}',
                      ),
                      icon: const Icon(Icons.directions_outlined),
                      label: Text(tr('Directions')),
                    ),
                  ),
                if (j.address.isNotEmpty && j.phone.isNotEmpty)
                  const SizedBox(width: 8),
                if (j.phone.isNotEmpty)
                  Expanded(
                    child: OutlinedButton.icon(
                      key: Key('driver-call-${j.id}'),
                      onPressed: () => openLink(
                        'tel:${j.phone.replaceAll(RegExp(r'[^0-9+]'), '')}',
                      ),
                      icon: const Icon(Icons.call_outlined),
                      label: Text(tr('Call')),
                    ),
                  ),
              ],
            ),
            const SizedBox(height: 8),
            ..._actions(j, busy),
          ],
        ),
      ),
    );
  }

  List<Widget> _actions(DeliveryJob j, bool busy) {
    Widget main(String key, String label, IconData icon, VoidCallback onTap) =>
        FilledButton.icon(
          key: Key('$key-${j.id}'),
          style: FilledButton.styleFrom(minimumSize: const Size.fromHeight(52)),
          onPressed: busy ? null : onTap,
          icon: busy
              ? const SizedBox.square(
                  dimension: 18,
                  child: CircularProgressIndicator(strokeWidth: 2),
                )
              : Icon(icon),
          label: Text(label),
        );
    Widget other(String key, String label, VoidCallback onTap) => TextButton(
          key: Key('$key-${j.id}'),
          onPressed: busy ? null : onTap,
          child: Text(label),
        );
    return switch (j.status) {
      'offered' => [
          main(
            'driver-accept',
            tr('Accept'),
            Icons.check,
            () => _act(j.id, () => _api.accept(j.id)),
          ),
          other('driver-decline', tr('Decline'), () => _decline(j)),
        ],
      'assigned' when j.mayCollect => [
          main(
            'driver-collected',
            tr('I have collected it'),
            Icons.inventory_2_outlined,
            () => _act(j.id, () => _api.collected(j.id)),
          ),
        ],
      'assigned' => [
          Text(
            tr('Collect it from the shop. It starts when they hand it over.'),
            textAlign: TextAlign.center,
          ),
        ],
      _ => [
          main(
            'driver-delivered',
            switch (j.proof) {
              'photo' => tr('Take a photo and finish'),
              'signature' => tr('Get a signature and finish'),
              'code' => tr('Enter the code and finish'),
              _ => tr('Delivered'),
            },
            switch (j.proof) {
              'photo' => Icons.photo_camera_outlined,
              'signature' => Icons.draw_outlined,
              'code' => Icons.pin_outlined,
              _ => Icons.check,
            },
            () => _deliver(j),
          ),
          other('driver-failed', tr("Couldn't deliver"), () => _failed(j)),
        ],
    };
  }
}

/// A finished delivery in a list.
class DoneTile extends StatelessWidget {
  const DoneTile({
    super.key,
    required this.job,
    required this.api,
    this.day = false,
  });

  final DeliveryJob job;
  final DeliveryApi api;

  /// Show the date too.
  final bool day;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final ok = job.status == 'delivered';
    final at = job.deliveredAt ?? job.outAt;
    return ListTile(
      key: Key('driver-done-${job.id}'),
      contentPadding: const EdgeInsets.symmetric(horizontal: 4),
      leading: Icon(
        ok ? Icons.check_circle : Icons.undo,
        color: ok ? Colors.green : theme.colorScheme.error,
      ),
      title: Text('${job.customer} · ${job.number}'),
      subtitle: Text(
        [
          if (at != null)
            day ? '${at.day}/${at.month}/${at.year} ${clock(at)}' : clock(at),
          if (!ok) tr("Couldn't deliver: {reason}", {'reason': job.reason}),
          if (ok && job.collect > 0)
            job.handedIn ? tr('Handed in') : tr('Not handed in yet'),
          if (job.pay > 0)
            tr('Earned {amount}', {
              'amount': formatMoney(job.pay / 100, job.currency),
            }),
        ].join(' · '),
      ),
      trailing: ok && job.collect > 0 ? Text(job.money) : null,
      onTap: job.proofUrl.isEmpty ? null : () => api.open(job.proofUrl),
    );
  }
}

class _History extends StatefulWidget {
  const _History({required this.api});

  final DeliveryApi api;

  @override
  State<_History> createState() => _HistoryState();
}

class _HistoryState extends State<_History> {
  final List<DeliveryJob> _jobs = [];
  int _page = 0;
  bool _more = true, _loading = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    _next();
  }

  Future<void> _next() async {
    if (_loading) return;
    setState(() {
      _loading = true;
      _error = null;
    });
    try {
      final r = await widget.api.history(_page + 1);
      if (!mounted) return;
      setState(() {
        _page++;
        _more = r.more;
        final have = {for (final j in _jobs) j.id};
        _jobs.addAll(r.jobs.where((j) => !have.contains(j.id)));
      });
    } on ApiException catch (e) {
      if (mounted) setState(() => _error = e.message);
    } finally {
      if (mounted) setState(() => _loading = false);
    }
  }

  @override
  Widget build(BuildContext context) => Align(
        alignment: Alignment.topCenter,
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 640),
          child: ListView(
            padding: const EdgeInsets.all(12),
            children: [
              for (final j in _jobs)
                DoneTile(job: j, api: widget.api, day: true),
              if (_error != null)
                Text(
                  _error!,
                  style: TextStyle(color: Theme.of(context).colorScheme.error),
                ),
              if (_loading)
                const Padding(
                  padding: EdgeInsets.all(24),
                  child: Center(child: CircularProgressIndicator()),
                )
              else if (_more || _error != null)
                TextButton(
                  key: const Key('driver-history-more'),
                  onPressed: _next,
                  child:
                      Text(_error != null ? tr('Try again') : tr('Show more')),
                )
              else if (_jobs.isEmpty)
                Padding(
                  padding: const EdgeInsets.all(40),
                  child: Center(child: Text(tr('No deliveries yet'))),
                ),
            ],
          ),
        ),
      );
}

class _AskDialog extends StatefulWidget {
  const _AskDialog({
    required this.title,
    required this.label,
    required this.action,
    this.digits = false,
    this.choices = const [],
  });

  final String title, label, action;
  final bool digits;
  final List<String> choices;

  @override
  State<_AskDialog> createState() => _AskDialogState();
}

class _AskDialogState extends State<_AskDialog> {
  final _text = TextEditingController();

  @override
  void dispose() {
    _text.dispose();
    super.dispose();
  }

  void _done() {
    final v = _text.text.trim();
    if (v.isNotEmpty) Navigator.pop(context, v);
  }

  @override
  Widget build(BuildContext context) => AlertDialog(
        title: Text(widget.title),
        content: SingleChildScrollView(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              if (widget.choices.isNotEmpty)
                Wrap(
                  spacing: 8,
                  runSpacing: 4,
                  children: [
                    for (final c in widget.choices)
                      ActionChip(
                        label: Text(c),
                        onPressed: () => setState(() => _text.text = c),
                      ),
                  ],
                ),
              TextField(
                key: const Key('delivery-ask'),
                controller: _text,
                autofocus: widget.choices.isEmpty,
                keyboardType: widget.digits ? TextInputType.number : null,
                textAlign: widget.digits ? TextAlign.center : TextAlign.start,
                style: widget.digits
                    ? Theme.of(context)
                        .textTheme
                        .headlineMedium
                        ?.copyWith(letterSpacing: 8)
                    : null,
                inputFormatters: widget.digits
                    ? [
                        FilteringTextInputFormatter.digitsOnly,
                        LengthLimitingTextInputFormatter(4),
                      ]
                    : [LengthLimitingTextInputFormatter(300)],
                decoration: InputDecoration(labelText: widget.label),
                onChanged: (_) => setState(() {}),
                onSubmitted: (_) => _done(),
              ),
            ],
          ),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context),
            child: Text(tr('Back')),
          ),
          FilledButton(
            key: const Key('delivery-ask-ok'),
            onPressed: _text.text.trim().isEmpty ? null : _done,
            child: Text(widget.action),
          ),
        ],
      );
}

class _SignatureDialog extends StatefulWidget {
  const _SignatureDialog({required this.job});

  final DeliveryJob job;

  @override
  State<_SignatureDialog> createState() => _SignatureDialogState();
}

class _SignatureDialogState extends State<_SignatureDialog> {
  final _pad = SignatureController();
  final _receiver = TextEditingController();

  @override
  void dispose() {
    _pad.dispose();
    _receiver.dispose();
    super.dispose();
  }

  Future<void> _done() async {
    final image = await _pad.png();
    if (image == null || !mounted) return;
    Navigator.pop(context, (image: image, receiver: _receiver.text.trim()));
  }

  @override
  Widget build(BuildContext context) => AlertDialog(
        insetPadding: const EdgeInsets.all(16),
        title: Text(tr('Sign for {number}', {'number': widget.job.number})),
        content: SizedBox(
          width: 480,
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              SignaturePad(key: const Key('signature-pad'), controller: _pad),
              Align(
                alignment: AlignmentDirectional.centerEnd,
                child:
                    TextButton(onPressed: _pad.clear, child: Text(tr('Clear'))),
              ),
              TextField(
                key: const Key('signature-receiver'),
                controller: _receiver,
                decoration: InputDecoration(
                  labelText: tr('Received by, if not {name}', {
                    'name': widget.job.customer,
                  }),
                ),
              ),
            ],
          ),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context),
            child: Text(tr('Back')),
          ),
          ListenableBuilder(
            listenable: _pad,
            builder: (_, __) => FilledButton(
              key: const Key('signature-ok'),
              onPressed: _pad.isEmpty ? null : _done,
              child: Text(tr('Delivered')),
            ),
          ),
        ],
      );
}
