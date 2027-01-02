import 'dart:async';

import 'package:flutter/material.dart';
import 'package:gofilament_admin/gofilament_admin.dart';

import 'api.dart';
import 'courier_dialogs.dart';

/// Where staff hand deliveries out: what is ready, what is on the road, what
/// came back and what arrived today. Several can be ticked and given to a
/// driver, a delivery company or a courier in one go. Columns on a wide screen, tabs on
/// a phone.
class DispatchBoard extends StatefulWidget {
  const DispatchBoard({
    super.key,
    required this.api,
    this.every = const Duration(seconds: 20),
  });

  final AdminApi api;
  final Duration every;

  @override
  State<DispatchBoard> createState() => _DispatchBoardState();
}

class _Lane {
  const _Lane(
    this.id,
    this.label,
    this.statuses,
    this.empty, {
    this.pick = false,
  });

  final String id, label, empty;
  final List<String> statuses;

  /// Jobs that can be ticked and given out together.
  final bool pick;
}

class _DispatchBoardState extends State<DispatchBoard> {
  late final DeliveryApi _api = DeliveryApi(widget.api);
  BoardData? _board;
  String? _error;
  String _place = '';
  final Set<String> _picked = {};
  bool _busy = false;
  int _asked = 0;
  Timer? _timer;

  @override
  void initState() {
    super.initState();
    _load();
    _timer = Timer.periodic(widget.every, (_) {
      if (!_busy) _load();
    });
  }

  @override
  void dispose() {
    _timer?.cancel();
    super.dispose();
  }

  /// A company's board starts with what shops offer it; a shop that uses
  /// companies also sees what waits for one to collect.
  List<_Lane> _lanesOf(BoardData b) => [
        if (b.mayDecline)
          _Lane('ready', tr('New'), const ['offered', 'ready'],
              tr('No new deliveries'), pick: true)
        else
          _Lane('ready', tr('Ready to go'), const ['ready'],
              tr('Nothing is waiting to go out'),
              pick: true),
        if (b.mayDecline)
          _Lane('waiting', tr('To collect'), const ['assigned'],
              tr('Nothing to collect'))
        else if (b.mayHandOver)
          _Lane('waiting', tr('To be collected'), const ['offered', 'assigned'],
              tr('Nothing waits to be collected')),
        _Lane(
          'out',
          tr('On the way'),
          b.mayDecline || b.mayHandOver
              ? const ['out']
              : const ['offered', 'assigned', 'out'],
          tr('Nothing is on the road'),
        ),
        _Lane('failed', b.mayDecline ? tr("Couldn't deliver") : tr('Came back'),
            const ['failed'], tr('Nothing came back'),
            pick: !b.mayDecline),
        _Lane('delivered', tr('Delivered today'), const ['delivered'],
            tr('Nothing delivered yet today')),
      ];

  Future<void> _load() async {
    final asked = ++_asked;
    try {
      final board = await _api.board(_place);
      if (mounted && asked == _asked) _show(board);
    } on ApiException catch (e) {
      if (mounted && asked == _asked) setState(() => _error = e.message);
    }
  }

  void _show(BoardData board) => setState(() {
        _board = board;
        _error = null;
        final free = {
          for (final l in _lanesOf(board).where((l) => l.pick))
            for (final j in board.jobs)
              if (l.statuses.contains(j.status)) j.id,
        };
        _picked.removeWhere((id) => !free.contains(id));
      });

  void _say(String text) => ScaffoldMessenger.of(context)
    ..hideCurrentSnackBar()
    ..showSnackBar(SnackBar(content: Text(text)));

  Future<void> _run(Future<void> Function() call) async {
    if (_busy) return;
    setState(() => _busy = true);
    _asked++; // a refresh already on its way is older than this
    try {
      await call();
    } on ApiException catch (e) {
      if (mounted) _say(e.message);
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  Future<void> _give(List<String> ids) async {
    final board = _board;
    if (board == null || ids.isEmpty) return;
    final to = await showDialog<Carrier>(
      context: context,
      builder: (_) =>
          _CarrierDialog(carriers: board.carriers, count: ids.length),
    );
    if (to == null || !mounted) return;
    if (to.isCourier) return _sendWith(to, board, ids);
    await _run(() async {
      final r = await _api.assign(ids, to.id, _place);
      if (!mounted) return;
      _show(r.board);
      if (r.refused.isEmpty) {
        _say(
          r.assigned == 1
              ? tr('Given to {name}', {'name': to.name})
              : tr('{n} given to {name}', {'n': r.assigned, 'name': to.name}),
        );
        return;
      }
      final numbers = {for (final j in board.jobs) j.id: j.number};
      await showDialog<void>(
        context: context,
        builder: (ctx) => AlertDialog(
          title: Text(tr('{n} not given out', {'n': r.refused.length})),
          content: SingleChildScrollView(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              mainAxisSize: MainAxisSize.min,
              children: [
                if (r.assigned > 0)
                  Text(
                    tr('{n} given to {name}.', {
                      'n': r.assigned,
                      'name': to.name,
                    }),
                  ),
                for (final e in r.refused.entries)
                  Padding(
                    padding: const EdgeInsets.only(top: 8),
                    child: Text('${numbers[e.key] ?? e.key}: ${e.value}'),
                  ),
              ],
            ),
          ),
          actions: [
            FilledButton(
              onPressed: () => Navigator.pop(ctx),
              child: Text(tr('OK')),
            ),
          ],
        ),
      );
    });
  }

  /// An outside courier needs a city for every order: staff check them first.
  Future<void> _sendWith(Carrier to, BoardData board, List<String> ids) =>
      _run(() async {
        final sent = await showDialog<int>(
          context: context,
          barrierDismissible: false,
          builder: (_) => SendWithCourier(
            api: _api,
            carrier: to,
            place: _place,
            jobs: board.jobs.where((j) => ids.contains(j.id)).toList(),
            onBoard: (b) {
              if (mounted) _show(b);
            },
          ),
        );
        if (sent != null && sent > 0 && mounted) {
          _say(tr('{n} booked with {name}', {'n': sent, 'name': to.name}));
        }
      });

  Future<void> _labels(List<DeliveryJob> jobs) => _run(() async {
        final pdf = await _api.labels([for (final j in jobs) j.id]);
        final name = jobs.length == 1 ? jobs.first.tracking : 'labels';
        if (!await saveFile('$name.pdf', pdf, 'application/pdf') && mounted) {
          _say(tr("The labels can't be saved on this device."));
        }
      });

  Future<void> _pickup(Carrier c, int parcels) => showDialog<void>(
        context: context,
        builder: (_) => CourierPickup(
            api: _api, carrier: c, place: _place, parcels: parcels),
      );

  bool _byCourier(DeliveryJob j) => j.carrier?.isCourier ?? false;

  Future<void> _fail(DeliveryJob j) => _byCourier(j)
      ? _why(
          j,
          'failed',
          tr('{number} came back', {'number': j.number}),
          tr('It came back'),
        )
      : _why(
          j,
          'failed',
          tr("Couldn't deliver {number}", {'number': j.number}),
          tr("Couldn't deliver"),
        );

  Future<void> _decline(DeliveryJob j) => _why(
        j,
        'decline',
        tr('Decline {number}', {'number': j.number}),
        tr('Decline'),
      );

  Future<void> _why(
    DeliveryJob j,
    String act,
    String title,
    String button,
  ) async {
    final text = TextEditingController();
    final reason = await showDialog<String>(
      context: context,
      builder: (ctx) => AlertDialog(
        title: Text(title),
        content: TextField(
          key: const Key('board-reason'),
          controller: text,
          autofocus: true,
          decoration: InputDecoration(labelText: tr('Why')),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(ctx),
            child: Text(tr('Back')),
          ),
          FilledButton(
            key: const Key('board-reason-ok'),
            onPressed: () => Navigator.pop(ctx, text.text.trim()),
            child: Text(button),
          ),
        ],
      ),
    );
    if (reason == null || !mounted) return;
    await _mark(j, act, reason: reason);
  }

  Future<void> _mark(DeliveryJob j, String act, {String reason = ''}) =>
      _run(() async {
        final board = await _api.mark(j.id, act, _place, reason: reason);
        if (mounted) _show(board);
      });

  @override
  Widget build(BuildContext context) {
    final board = _board;
    if (board == null) {
      return Center(
        child: _error == null
            ? const CircularProgressIndicator()
            : Text(_error!, key: const Key('board-error')),
      );
    }
    return LayoutBuilder(
      builder: (context, box) {
        final wide = box.maxWidth >= 900;
        final lanes = _lanesOf(board);
        List<DeliveryJob> of(_Lane l) =>
            board.jobs.where((j) => l.statuses.contains(j.status)).toList();
        return Column(
          children: [
            _header(board),
            _couriers(board),
            if (_error != null)
              Text(
                _error!,
                style: TextStyle(color: Theme.of(context).colorScheme.error),
              ),
            Expanded(
              child: wide
                  ? Row(
                      crossAxisAlignment: CrossAxisAlignment.stretch,
                      children: [
                        for (final l in lanes)
                          Expanded(
                            child: Column(
                              crossAxisAlignment: CrossAxisAlignment.start,
                              children: [
                                Padding(
                                  padding: const EdgeInsets.fromLTRB(
                                    12,
                                    8,
                                    12,
                                    4,
                                  ),
                                  child: Text(
                                    '${l.label} (${of(l).length})',
                                    style: Theme.of(context)
                                        .textTheme
                                        .titleMedium
                                        ?.copyWith(fontWeight: FontWeight.w700),
                                  ),
                                ),
                                Expanded(child: _list(board, l, of(l))),
                              ],
                            ),
                          ),
                      ],
                    )
                  : DefaultTabController(
                      length: lanes.length,
                      child: Column(
                        children: [
                          TabBar(
                            isScrollable: true,
                            tabs: [
                              for (final l in lanes)
                                Tab(text: '${l.label} (${of(l).length})'),
                            ],
                          ),
                          Expanded(
                            child: TabBarView(
                              children: [
                                for (final l in lanes) _list(board, l, of(l)),
                              ],
                            ),
                          ),
                        ],
                      ),
                    ),
            ),
            if (_picked.isNotEmpty)
              Material(
                elevation: 8,
                child: Padding(
                  padding: const EdgeInsets.all(12),
                  child: Row(
                    children: [
                      Expanded(
                        child: Text(tr('{n} chosen', {'n': _picked.length})),
                      ),
                      TextButton(
                        onPressed: () => setState(_picked.clear),
                        child: Text(tr('Clear')),
                      ),
                      const SizedBox(width: 8),
                      FilledButton.icon(
                        key: const Key('board-give'),
                        onPressed: _busy ? null : () => _give(_picked.toList()),
                        icon: const Icon(Icons.delivery_dining),
                        label: Text(tr('Give to…')),
                      ),
                    ],
                  ),
                ),
              ),
          ],
        );
      },
    );
  }

  Widget _header(BoardData board) {
    final scheme = Theme.of(context).colorScheme;
    return Padding(
      padding: const EdgeInsets.fromLTRB(12, 12, 12, 4),
      child: Row(
        children: [
          Expanded(
            child: Wrap(
              spacing: 8,
              runSpacing: 8,
              crossAxisAlignment: WrapCrossAlignment.center,
              children: [
                if (board.places.isNotEmpty)
                  DropdownButton<String>(
                    key: const Key('board-place'),
                    value: board.place,
                    items: [
                      for (final p in board.places)
                        DropdownMenuItem(value: p.id, child: Text(p.name)),
                    ],
                    onChanged: (v) {
                      setState(() {
                        _place = v ?? '';
                        _picked.clear();
                      });
                      _load();
                    },
                  ),
                for (final c in board.carriers)
                  Chip(
                    avatar: Icon(
                      carrierIcon(c),
                      size: 18,
                      color: c.onDuty ? null : scheme.outline,
                    ),
                    label: Text(
                      !c.onDuty && c.out == 0
                          ? tr('{name}: off duty', {'name': c.name})
                          : tr('{name}: {n} out', {'name': c.name, 'n': c.out}),
                    ),
                  ),
                if (board.carriers.isEmpty)
                  Text(tr(
                      'There is nobody to give it to yet. Add a driver first.')),
              ],
            ),
          ),
          IconButton(
            tooltip: tr('Refresh'),
            onPressed: _load,
            icon: const Icon(Icons.refresh),
          ),
        ],
      ),
    );
  }

  /// What can be done for all the parcels that wait for a courier.
  Widget _couriers(BoardData board) {
    if (!board.mayAssign) return const SizedBox.shrink();
    final booked = board.jobs
        .where((j) =>
            j.status == 'assigned' && _byCourier(j) && j.tracking.isNotEmpty)
        .toList();
    if (booked.isEmpty) return const SizedBox.shrink();
    return Container(
      alignment: Alignment.centerLeft,
      padding: const EdgeInsets.fromLTRB(12, 4, 12, 4),
      child: Wrap(
        spacing: 8,
        runSpacing: 8,
        children: [
          OutlinedButton.icon(
            key: const Key('board-labels'),
            onPressed: _busy ? null : () => _labels(booked),
            icon: const Icon(Icons.print),
            label: Text(booked.length == 1
                ? tr('Print the label')
                : tr('Print {n} labels', {'n': booked.length})),
          ),
          for (final c in board.carriers)
            if (c.vehicles.isNotEmpty &&
                booked.any((j) => j.carrier!.id == c.id))
              OutlinedButton.icon(
                key: Key('board-pickup-${c.id}'),
                onPressed: _busy
                    ? null
                    : () => _pickup(
                        c, booked.where((j) => j.carrier!.id == c.id).length),
                icon: const Icon(Icons.local_shipping),
                label: Text(tr('Ask {name} to collect', {'name': c.name})),
              ),
        ],
      ),
    );
  }

  Widget _list(BoardData board, _Lane lane, List<DeliveryJob> jobs) {
    if (jobs.isEmpty) {
      return Padding(
        padding: const EdgeInsets.all(12),
        child: Text(
          lane.empty,
          style: TextStyle(
            color: Theme.of(context).colorScheme.onSurfaceVariant,
          ),
        ),
      );
    }
    return ListView.builder(
      padding: const EdgeInsets.fromLTRB(8, 0, 8, 12),
      itemCount: jobs.length,
      itemBuilder: (_, i) => _card(board, lane, jobs[i]),
    );
  }

  Widget _card(BoardData board, _Lane lane, DeliveryJob j) {
    final theme = Theme.of(context);
    final pick = lane.pick && board.mayAssign;
    final picked = _picked.contains(j.id);
    final due = j.due;
    final muted = TextStyle(color: theme.colorScheme.onSurfaceVariant);
    final decline = (label: tr('Decline'), run: () => _decline(j));
    final move = (label: tr('Give to someone else'), run: () => _give([j.id]));
    final List<({String label, VoidCallback run})> menu = !board.mayAssign
        ? const []
        : switch (lane.id) {
            'ready' when board.mayDecline => [decline],
            'waiting' when board.mayDecline => [
                if (j.mayCollect)
                  (label: tr('It has left'), run: () => _mark(j, 'collected')),
                move,
                decline,
              ],
            'waiting' => [
                if (j.tracking.isNotEmpty)
                  (label: tr('Print the label'), run: () => _labels([j])),
                if (j.status == 'assigned')
                  (label: tr('It has left'), run: () => _mark(j, 'left')),
                (label: tr('Take it back'), run: () => _mark(j, 'back')),
              ],
            // the shop can't move what a company has on the road
            'out' => [
                (label: tr('Delivered'), run: () => _mark(j, 'delivered')),
                (
                  label: _byCourier(j)
                      ? tr('It came back')
                      : tr("Couldn't deliver"),
                  run: () => _fail(j)
                ),
                if (!(j.carrier?.isCompany ?? false) && !_byCourier(j)) move,
              ],
            _ => const [],
          };
    void toggle() =>
        setState(() => picked ? _picked.remove(j.id) : _picked.add(j.id));
    return Card(
      key: Key('board-job-${j.id}'),
      color: picked ? theme.colorScheme.secondaryContainer : null,
      clipBehavior: Clip.antiAlias,
      child: InkWell(
        onTap: pick ? toggle : null,
        child: Padding(
          padding: const EdgeInsets.all(12),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              Row(
                children: [
                  if (pick)
                    SizedBox(
                      width: 32,
                      height: 24,
                      child: Checkbox(
                        key: Key('board-pick-${j.id}'),
                        value: picked,
                        onChanged: (_) => toggle(),
                      ),
                    ),
                  Expanded(
                    child: Text(
                      j.number,
                      style: const TextStyle(fontWeight: FontWeight.w700),
                    ),
                  ),
                  if (j.status == 'delivered' && j.deliveredAt != null)
                    Text(clock(j.deliveredAt!), style: muted)
                  else if (j.window.isNotEmpty)
                    Flexible(
                      child: Text(
                        j.window,
                        style: j.late
                            ? TextStyle(color: theme.colorScheme.error)
                            : muted,
                      ),
                    )
                  else if (due != null && lane.id != 'failed')
                    Text(
                      j.late
                          ? tr('Late, due {time}', {'time': clock(due)})
                          : tr('By {time}', {'time': clock(due)}),
                      style: j.late
                          ? TextStyle(
                              color: theme.colorScheme.error,
                              fontWeight: FontWeight.w700,
                            )
                          : muted,
                    ),
                ],
              ),
              const SizedBox(height: 4),
              if (j.shop.isNotEmpty)
                Text(
                  j.shop,
                  style: TextStyle(color: theme.colorScheme.primary),
                ),
              if (j.status == 'offered' &&
                  (lane.id == 'waiting' || j.answerBy != null))
                Text(
                  j.answerBy == null
                      ? tr('Not answered yet')
                      : tr('Answer by {time}', {'time': clock(j.answerBy!)}),
                  style: muted,
                ),
              if (j.customer.isNotEmpty) Text(j.customer),
              if (j.address.isNotEmpty)
                Text(
                  j.area.isEmpty ? j.address : '${j.address} · ${j.area}',
                  style: muted,
                ),
              if (j.status == 'offered' && j.pay > 0)
                Text(tr('Delivery charge {amount}', {'amount': j.payMoney})),
              if (j.carrier != null)
                Padding(
                  padding: const EdgeInsets.only(top: 4),
                  child: Text(
                    j.outAt != null && lane.id == 'out'
                        ? tr('With {name} since {time}', {
                            'name': j.carrier!.name,
                            'time': clock(j.outAt!),
                          })
                        : j.carrier!.name,
                  ),
                ),
              if (j.tracking.isNotEmpty)
                SelectableText(
                  tr('Parcel {number}', {'number': j.tracking}),
                  style: muted,
                ),
              if (j.progress.isNotEmpty && lane.id != 'delivered')
                Text(j.progress,
                    style: TextStyle(color: theme.colorScheme.primary)),
              if (j.reason.isNotEmpty)
                Text(
                  j.reason,
                  style: TextStyle(color: theme.colorScheme.error),
                ),
              Row(
                children: [
                  Expanded(
                    child: Text(
                      j.collect > 0
                          ? tr(
                              lane.id == 'delivered'
                                  ? 'Collected {amount}'
                                  : 'Collect {amount}',
                              {'amount': j.money},
                            )
                          : tr('Paid'),
                      style: const TextStyle(fontWeight: FontWeight.w600),
                    ),
                  ),
                  if (j.proofUrl.isNotEmpty)
                    TextButton(
                      key: Key('board-proof-${j.id}'),
                      onPressed: () => _api.open(j.proofUrl),
                      child: Text(tr('Proof')),
                    ),
                  if (menu.isNotEmpty)
                    PopupMenuButton<VoidCallback>(
                      key: Key('board-menu-${j.id}'),
                      enabled: !_busy,
                      onSelected: (run) => run(),
                      itemBuilder: (_) => [
                        for (final m in menu)
                          PopupMenuItem(value: m.run, child: Text(m.label)),
                      ],
                    ),
                ],
              ),
            ],
          ),
        ),
      ),
    );
  }
}

class _CarrierDialog extends StatelessWidget {
  const _CarrierDialog({required this.carriers, required this.count});

  final List<Carrier> carriers;
  final int count;

  @override
  Widget build(BuildContext context) => SimpleDialog(
        title: Text(
          count == 1
              ? tr('Who takes it?')
              : tr('Who takes these {n}?', {'n': count}),
        ),
        children: [
          if (carriers.isEmpty)
            Padding(
              padding: const EdgeInsets.symmetric(horizontal: 24, vertical: 8),
              child: Text(
                  tr('There is nobody to give it to yet. Add a driver first.')),
            ),
          for (final c in carriers)
            SimpleDialogOption(
              key: Key('board-carrier-${c.id}'),
              onPressed: () => Navigator.pop(context, c),
              child: ListTile(
                contentPadding: EdgeInsets.zero,
                leading: Icon(carrierIcon(c)),
                title: Text(c.name),
                subtitle: Text(
                  [
                    if (!c.onDuty) tr('Off duty'),
                    c.out == 0 ? tr('Free') : tr('{n} out', {'n': c.out}),
                  ].join(' · '),
                ),
              ),
            ),
        ],
      );
}
