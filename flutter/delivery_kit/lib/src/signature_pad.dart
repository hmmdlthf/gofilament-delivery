import 'dart:typed_data';
import 'dart:ui' as ui;

import 'package:flutter/material.dart';

/// The strokes drawn on a [SignaturePad].
class SignatureController extends ChangeNotifier {
  final List<List<Offset>> _strokes = [];
  Size _size = Size.zero;

  bool get isEmpty => _strokes.isEmpty;

  void clear() {
    _strokes.clear();
    notifyListeners();
  }

  void _start(Offset at) {
    _strokes.add([at]);
    notifyListeners();
  }

  void _move(Offset at) {
    if (_strokes.isEmpty) return;
    _strokes.last.add(at);
    notifyListeners();
  }

  /// The signature as a PNG in black on white, whatever the app's theme;
  /// null while nothing is drawn.
  Future<Uint8List?> png() async {
    if (isEmpty || _size.isEmpty) return null;
    final recorder = ui.PictureRecorder();
    final canvas = Canvas(recorder)..scale(2);
    canvas.drawRect(Offset.zero & _size, Paint()..color = Colors.white);
    _draw(canvas, _strokes, Colors.black);
    final image = await recorder.endRecording().toImage(
          (_size.width * 2).round(),
          (_size.height * 2).round(),
        );
    final data = await image.toByteData(format: ui.ImageByteFormat.png);
    image.dispose();
    return data?.buffer.asUint8List();
  }
}

void _draw(Canvas canvas, List<List<Offset>> strokes, Color color) {
  final line = Paint()
    ..color = color
    ..strokeWidth = 3
    ..strokeCap = StrokeCap.round
    ..strokeJoin = StrokeJoin.round
    ..style = PaintingStyle.stroke;
  for (final s in strokes) {
    if (s.length == 1) {
      canvas.drawCircle(s.first, 1.5, Paint()..color = color);
      continue;
    }
    final path = Path()..moveTo(s.first.dx, s.first.dy);
    for (final p in s.skip(1)) {
      path.lineTo(p.dx, p.dy);
    }
    canvas.drawPath(path, line);
  }
}

/// A box to sign in with a finger.
class SignaturePad extends StatelessWidget {
  const SignaturePad({super.key, required this.controller, this.height = 200});

  final SignatureController controller;
  final double height;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Container(
      height: height,
      decoration: BoxDecoration(
        color: scheme.surface,
        border: Border.all(color: scheme.outline),
        borderRadius: BorderRadius.circular(8),
      ),
      clipBehavior: Clip.antiAlias,
      child: LayoutBuilder(
        builder: (context, box) {
          controller._size = box.biggest;
          // pan, not a scroll: the dialog around it must not move
          return GestureDetector(
            onPanStart: (d) => controller._start(d.localPosition),
            onPanUpdate: (d) => controller._move(d.localPosition),
            child: CustomPaint(
              size: box.biggest,
              painter: _SignaturePainter(controller, scheme.onSurface),
            ),
          );
        },
      ),
    );
  }
}

class _SignaturePainter extends CustomPainter {
  _SignaturePainter(this.controller, this.color) : super(repaint: controller);

  final SignatureController controller;
  final Color color;

  @override
  void paint(Canvas canvas, Size size) =>
      _draw(canvas, controller._strokes, color);

  @override
  bool shouldRepaint(_SignaturePainter old) =>
      old.controller != controller || old.color != color;
}
