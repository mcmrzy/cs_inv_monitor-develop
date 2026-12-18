import 'dart:async';
import 'dart:convert';
import 'dart:math';

import 'package:cryptography/cryptography.dart';
import 'package:http/http.dart' as http;
import 'package:inv_app/core/config/app_config.dart';
import 'package:shared_preferences/shared_preferences.dart';

class EndpointMigrationService {
  EndpointMigrationService(
    this._preferences, {
    void Function(String)? onSwitch,
    String origin = _defaultOrigin,
    String publicKey = _defaultPublicKey,
    http.Client Function()? createClient,
  })  : _onSwitch = onSwitch,
        _origin = origin,
        _publicKey = publicKey,
        _createClient = createClient ?? http.Client.new;

  static const _defaultOrigin =
      String.fromEnvironment('ENDPOINT_CONFIG_ORIGIN');
  static const _defaultPublicKey =
      String.fromEnvironment('ENDPOINT_CONFIG_PUBLIC_KEY');
  static const _path = '/config/endpoints/v1/app';
  static const _storageKey = 'signed_api_endpoint_v1';
  static const _cohortKey = 'api_endpoint_cohort_v1';
  static const _networkTimeout = Duration(seconds: 4);

  final SharedPreferences _preferences;
  final void Function(String)? _onSwitch;
  final String _origin, _publicKey;
  final http.Client Function() _createClient;
  final Ed25519 _verifier = Ed25519();
  Timer? _timer;
  Future<void>? _refreshing;
  _SignedEndpoint? _accepted;
  _SignedEndpoint? _previous;
  int _consecutiveFailures = 0;

  Future<void> start() async {
    if (_trustKey() == null || _configurationUri() == null) return;
    await _restore();
    unawaited(refresh());
    _timer ??= Timer.periodic(const Duration(minutes: 2), (_) {
      unawaited(refresh());
    });
  }

  void dispose() => _timer?.cancel();

  Future<void> refresh() =>
      _refreshing ??= _refresh().whenComplete(() => _refreshing = null);

  Future<void> _restore() async {
    final saved = _preferences.getString(_storageKey);
    if (saved == null) return;
    try {
      final record = jsonDecode(saved) as Map<String, dynamic>;
      _accepted = await _verify(record['active']);
      _previous = await _verify(record['previous']);
      final accepted = _accepted;
      if (accepted != null) _setActive(accepted.base);
    } catch (_) {
      // Invalid or incomplete storage restores the build-time API route.
    }
  }

  Future<void> _refresh() async {
    final bootstrap = _configurationUri();
    if (bootstrap == null || _trustKey() == null) return;
    try {
      var cohort = _preferences.getInt(_cohortKey);
      if (cohort == null || cohort < 0 || cohort >= 10000) {
        cohort = Random.secure().nextInt(10000);
        if (!await _preferences.setInt(_cohortKey, cohort)) return;
      }
      final incoming = await _fetch(bootstrap, cohort);
      final accepted = _accepted;
      if (incoming != null && incoming.revision > (accepted?.revision ?? 0)) {
        final probe = await _fetch(
          incoming.base.replace(path: '/api/v1$_path'),
          cohort,
        );
        if (probe != null &&
            probe.revision == incoming.revision &&
            probe.base == incoming.base &&
            await _preferences.setString(
              _storageKey,
              jsonEncode({'active': incoming.wire, 'previous': accepted?.wire}),
            )) {
          _accepted = incoming;
          _previous = accepted;
          _consecutiveFailures = 0;
          _setActive(incoming.base);
          return;
        }
      }
      if (accepted == null) return;
      final reachable = await _reachable(accepted.base);
      if (reachable) {
        _consecutiveFailures = 0;
        _setActive(accepted.base);
      } else if (++_consecutiveFailures >= 2) {
        final fallback =
            _previous?.base ?? Uri.parse(AppConfig.defaultApiBaseUrl);
        if (await _reachable(fallback)) _setActive(fallback);
      }
    } catch (_) {
      // A failed migration leaves the established API and session available.
    }
  }

  void _setActive(Uri base) {
    if (base.toString() == AppConfig.apiBaseUrl) return;
    AppConfig.useVerifiedApiBaseUrl(base.toString());
    _onSwitch?.call(base.toString());
  }

  Uri? _configurationUri() {
    final uri = Uri.tryParse(_origin);
    if (uri == null ||
        !_secureOrigin(uri) ||
        (uri.path.isNotEmpty && uri.path != '/')) {
      return null;
    }
    return uri.replace(path: '/api/v1$_path');
  }

  static bool _secureOrigin(Uri uri) =>
      uri.scheme == 'https' &&
      uri.host.contains('.') &&
      uri.userInfo.isEmpty &&
      !uri.hasQuery &&
      !uri.hasFragment &&
      uri.port >= 1 &&
      uri.port <= 65535;

  SimplePublicKey? _trustKey() {
    final bytes = _hex(_publicKey, 32);
    if (bytes == null || bytes.every((byte) => byte == 0)) return null;
    return SimplePublicKey(bytes, type: KeyPairType.ed25519);
  }

  Future<_SignedEndpoint?> _verify(Object? wire) async {
    if (wire is! Map<String, dynamic>) return null;
    final key = _trustKey();
    final payload = wire['payload'];
    final signature = _hex(wire['signature'], 64);
    if (key == null ||
        signature == null ||
        payload is! String ||
        !RegExp(r'^[A-Za-z0-9_-]{1,768}$').hasMatch(payload)) {
      return null;
    }
    final bytes = base64Url.decode(base64Url.normalize(payload));
    if (base64Url.encode(bytes).replaceAll('=', '') != payload) return null;
    final valid = await _verifier.verify(
      [...ascii.encode('CSERGY-ENDPOINTS-V1\n'), ...bytes],
      signature: Signature(signature, publicKey: key),
    );
    if (!valid) return null;
    final values = jsonDecode(utf8.decode(bytes));
    if (values is! Map<String, dynamic> || values['scope'] != 'app') {
      return null;
    }
    final revision = values['revision'];
    final rawUrl = values['api_base_url'];
    if (revision is! int ||
        revision < 1 ||
        revision > 2147483647 ||
        rawUrl is! String) {
      return null;
    }
    final base = Uri.tryParse(rawUrl);
    if (base == null || !_secureOrigin(base) || base.path != '/api/v1') {
      return null;
    }
    return _SignedEndpoint(base, revision, wire);
  }

  static List<int>? _hex(Object? text, int length) {
    if (text is! String ||
        text.length != length * 2 ||
        !RegExp(r'^[a-f0-9]+$').hasMatch(text)) {
      return null;
    }
    return List.generate(
      length,
      (i) => int.parse(text.substring(2 * i, 2 * i + 2), radix: 16),
    );
  }

  Future<_SignedEndpoint?> _fetch(Uri uri, int cohort) async {
    final client = _createClient();
    try {
      final data = await (() async {
        final request = http.Request('GET', uri)..followRedirects = false;
        request.headers['X-Endpoint-Cohort'] = cohort.toString();
        final response = await client.send(request);
        if (response.statusCode != 200) return null;
        final bytes = <int>[];
        await for (final chunk in response.stream) {
          if (bytes.length + chunk.length > 2048) return null;
          bytes.addAll(chunk);
        }
        return jsonDecode(utf8.decode(bytes));
      })()
          .timeout(_networkTimeout);
      if (data is! Map<String, dynamic> || data['code'] != 0) return null;
      return await _verify(data['data']);
    } catch (_) {
      return null;
    } finally {
      client.close();
    }
  }

  Future<bool> _reachable(Uri base) async {
    if (!_secureOrigin(base)) return false;
    final client = _createClient();
    try {
      final probe = base.replace(path: '/api/v1/config/public');
      final response = await client
          .send(http.Request('GET', probe)..followRedirects = false)
          .timeout(_networkTimeout);
      return response.statusCode == 200;
    } catch (_) {
      return false;
    } finally {
      client.close();
    }
  }
}

class _SignedEndpoint {
  _SignedEndpoint(this.base, this.revision, this.wire);
  final Uri base;
  final int revision;
  final Map<String, dynamic> wire;
}
