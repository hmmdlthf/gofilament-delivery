import 'dart:async';

import 'package:flutter/material.dart';
import 'package:gofilament_admin/gofilament_admin.dart';

import 'api.dart';

IconData carrierIcon(Carrier c) => c.isCourier
    ? Icons.local_shipping
    : c.isCompany
        ? Icons.business
        : Icons.motorcycle;

/// Books orders with an outside courier. Every order needs a city as the
/// courier calls it: the server suggests one, and staff check it. Orders are
/// booked one by one, and those refused stay with the reason. Closes with
/// how many were booked.
class SendWithCourier extends StatefulWidget {
  const SendWithCourier({
    super.key,
    required this.api,
    required this.carrier,
    required this.place,
    required this.jobs,
    required this.onBoard,
  });

  final DeliveryApi api;
  final Carrier carrier;

  /// The branch the board shows.
  final String place;
  final List<DeliveryJob> jobs;
  final void Function(BoardData) onBoard;

  @override
  State<SendWithCourier> createState() => _SendWithCourierState();
}

class _Parcel {
  _Parcel(this.job, this.place, String contents)
      : contents = TextEditingController(text: contents);

  final DeliveryJob job;
  CourierPlace? place;
  final TextEditingController contents;
  String? error;
}

class _SendWithCourierState extends State<SendWithCourier> {
  List<_Parcel>? _parcels;
  String? _error;
  bool _busy = false;
  int _sent = 0;

  @override
  void initState() {
    super.initState();
    _suggest();
  }

  @override
  void dispose() {
    for (final p in _parcels ?? const <_Parcel>[]) {
      p.contents.dispose();
    }
    super.dispose();
  }

  Future<void> _suggest() async {
    try {
      final by = {
        for (final s in await widget.api
            .suggest(widget.carrier.id, [for (final j in widget.jobs) j.id]))
          s.id: s,
      };
      if (!mounted) return;
      setState(() => _parcels = [
            for (final j in widget.jobs)
              _Parcel(j, by[j.id]?.place, by[j.id]?.contents ?? ''),
          ]);
    } on ApiException catch (e) {
      if (mounted) setState(() => _error = e.message);
    }
  }

  Future<void> _send() async {
    final parcels = _parcels!;
    setState(() {
      _busy = true;
      for (final p in parcels) {
        p.error = p.place == null ? tr('Choose the city.') : null;
      }
    });
    if (parcels.any((p) => p.error != null)) {
      setState(() => _busy = false);
      return;
    }
    for (final p in [...parcels]) {
      try {
        final board = await widget.api.sendWith(p.job.id, widget.carrier.id,
            p.place!.id, p.contents.text.trim(), widget.place);
        _sent++;
        widget.onBoard(board);
        if (!mounted) return;
        setState(() => parcels.remove(p));
      } on ApiException catch (e) {
        if (!mounted) return;
        setState(() => p.error = e.message);
      }
    }
    if (parcels.isEmpty) {
      Navigator.pop(context, _sent);
    } else {
      setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final parcels = _parcels;
    return PopScope(
      canPop: !_busy,
      child: AlertDialog(
        title: Text(tr('Send with {name}', {'name': widget.carrier.name})),
        content: SizedBox(
          width: 520,
          child: _error != null
              ? Text(_error!, key: const Key('courier-error'))
              : parcels == null
                  ? const SizedBox(
                      height: 80,
                      child: Center(child: CircularProgressIndicator()),
                    )
                  : ListView.separated(
                      shrinkWrap: true,
                      itemCount: parcels.length,
                      separatorBuilder: (_, __) => const Divider(height: 24),
                      itemBuilder: (_, i) => _row(parcels[i]),
                    ),
        ),
        actions: [
          TextButton(
            onPressed: _busy ? null : () => Navigator.pop(context, _sent),
            child: Text(tr(_sent > 0 ? 'Close' : 'Cancel')),
          ),
          FilledButton(
            key: const Key('courier-send'),
            onPressed: _busy || parcels == null ? null : _send,
            child: Text(_busy ? tr('Sending…') : tr('Send')),
          ),
        ],
      ),
    );
  }

  Widget _row(_Parcel p) {
    final theme = Theme.of(context);
    final muted = TextStyle(color: theme.colorScheme.onSurfaceVariant);
    return Column(
      key: ValueKey(p.job.id),
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        Text('${p.job.number} · ${p.job.customer}',
            style: const TextStyle(fontWeight: FontWeight.w700)),
        Text(
          [p.job.address, p.job.area].where((s) => s.isNotEmpty).join(' · '),
          style: muted,
        ),
        Text(
          p.job.collect > 0
              ? tr('Collect {amount}', {'amount': p.job.money})
              : tr('Paid'),
          style: muted,
        ),
        const SizedBox(height: 8),
        OutlinedButton.icon(
          key: Key('courier-city-${p.job.id}'),
          onPressed: _busy
              ? null
              : () async {
                  final place = await showDialog<CourierPlace>(
                    context: context,
                    builder: (_) =>
                        _FindPlace(api: widget.api, carrier: widget.carrier.id),
                  );
                  if (place != null && mounted) {
                    setState(() {
                      p.place = place;
                      p.error = null;
                    });
                  }
                },
          icon: const Icon(Icons.place_outlined),
          label: Text(p.place?.name ?? tr('Choose the city')),
          style: OutlinedButton.styleFrom(alignment: Alignment.centerLeft),
        ),
        const SizedBox(height: 8),
        TextField(
          key: Key('courier-contents-${p.job.id}'),
          controller: p.contents,
          enabled: !_busy,
          decoration:
              InputDecoration(labelText: tr("What's in it"), isDense: true),
        ),
        if (p.error != null)
          Padding(
            padding: const EdgeInsets.only(top: 4),
            child: Text(p.error!,
                style: TextStyle(color: theme.colorScheme.error)),
          ),
      ],
    );
  }
}

/// Finds a city of the courier by its name.
class _FindPlace extends StatefulWidget {
  const _FindPlace({required this.api, required this.carrier});

  final DeliveryApi api;
  final String carrier;

  @override
  State<_FindPlace> createState() => _FindPlaceState();
}

class _FindPlaceState extends State<_FindPlace> {
  List<CourierPlace>? _found;
  String? _error;
  Timer? _wait;
  int _asked = 0;

  @override
  void dispose() {
    _wait?.cancel();
    super.dispose();
  }

  void _typed(String q) {
    _wait?.cancel();
    _wait = Timer(const Duration(milliseconds: 300), () => _find(q.trim()));
  }

  Future<void> _find(String q) async {
    final asked = ++_asked;
    if (q.isEmpty) return setState(() => _found = null);
    try {
      final found = await widget.api.courierPlaces(widget.carrier, q);
      if (mounted && asked == _asked) {
        setState(() {
          _found = found;
          _error = null;
        });
      }
    } on ApiException catch (e) {
      if (mounted && asked == _asked) setState(() => _error = e.message);
    }
  }

  @override
  Widget build(BuildContext context) => AlertDialog(
        title: Text(tr('Choose the city')),
        content: SizedBox(
          width: 420,
          height: 360,
          child: Column(
            children: [
              TextField(
                key: const Key('courier-find'),
                autofocus: true,
                onChanged: _typed,
                decoration: InputDecoration(
                  hintText: tr('City or town'),
                  prefixIcon: const Icon(Icons.search),
                ),
              ),
              if (_error != null) Text(_error!),
              if (_found?.isEmpty ?? false)
                Padding(
                  padding: const EdgeInsets.all(16),
                  child: Text(tr('Nothing found. Check the spelling.')),
                ),
              Expanded(
                child: ListView(
                  children: [
                    for (final p in _found ?? const <CourierPlace>[])
                      ListTile(
                        key: Key('courier-place-${p.id}'),
                        title: Text(p.name),
                        onTap: () => Navigator.pop(context, p),
                      ),
                  ],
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
        ],
      );
}

/// Asks a courier to come for the parcels, and shows its answer.
class CourierPickup extends StatefulWidget {
  const CourierPickup({
    super.key,
    required this.api,
    required this.carrier,
    required this.place,
    required this.parcels,
  });

  final DeliveryApi api;
  final Carrier carrier;
  final String place;
  final int parcels;

  @override
  State<CourierPickup> createState() => _CourierPickupState();
}

class _CourierPickupState extends State<CourierPickup> {
  late String _vehicle = widget.carrier.vehicles.first;
  late final _count = TextEditingController(text: '${widget.parcels}');
  final _note = TextEditingController();
  bool _busy = false;
  String? _error, _answer;

  @override
  void dispose() {
    _count.dispose();
    _note.dispose();
    super.dispose();
  }

  Future<void> _ask() async {
    final n = int.tryParse(_count.text.trim()) ?? 0;
    if (n < 1) {
      return setState(() => _error = tr('How many parcels are there?'));
    }
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final answer = await widget.api.pickup(widget.carrier.id, widget.place,
          vehicle: _vehicle, parcels: n, note: _note.text.trim());
      if (mounted) {
        setState(() => _answer = answer.isEmpty
            ? tr('{name} was asked to collect.', {'name': widget.carrier.name})
            : answer);
      }
    } on ApiException catch (e) {
      if (mounted) setState(() => _error = e.message);
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) => AlertDialog(
        title: Text(tr('Ask {name} to collect', {'name': widget.carrier.name})),
        content: SizedBox(
          width: 380,
          child: _answer != null
              ? Text(_answer!, key: const Key('pickup-answer'))
              : SingleChildScrollView(
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      DropdownButtonFormField<String>(
                        key: const Key('pickup-vehicle'),
                        // ignore: deprecated_member_use, initialValue needs a newer Flutter
                        value: _vehicle,
                        decoration: InputDecoration(labelText: tr('Vehicle')),
                        items: [
                          for (final v in widget.carrier.vehicles)
                            DropdownMenuItem(value: v, child: Text(tr(v))),
                        ],
                        onChanged: (v) => _vehicle = v ?? _vehicle,
                      ),
                      TextField(
                        key: const Key('pickup-count'),
                        controller: _count,
                        keyboardType: TextInputType.number,
                        decoration: InputDecoration(labelText: tr('Parcels')),
                      ),
                      TextField(
                        controller: _note,
                        decoration: InputDecoration(labelText: tr('Note')),
                      ),
                      if (_error != null)
                        Padding(
                          padding: const EdgeInsets.only(top: 8),
                          child: Text(_error!,
                              style: TextStyle(
                                  color: Theme.of(context).colorScheme.error)),
                        ),
                    ],
                  ),
                ),
        ),
        actions: _answer != null
            ? [
                FilledButton(
                  onPressed: () => Navigator.pop(context),
                  child: Text(tr('OK')),
                ),
              ]
            : [
                TextButton(
                  onPressed: _busy ? null : () => Navigator.pop(context),
                  child: Text(tr('Cancel')),
                ),
                FilledButton(
                  key: const Key('pickup-ask'),
                  onPressed: _busy ? null : _ask,
                  child: Text(tr('Ask')),
                ),
              ],
      );
}
