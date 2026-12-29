"""Require explicit go test -json passes; never forward raw test output."""

import json
import sys

MODULE = 'github.com/jtprogru/dumbwaiter/'
TESTS = {
    'cmd/dumbwaiter': [
        'TestSecretsStayPrivate', 'TestCLIStartup', 'TestHeaderValidationBeforeListen',
    ],
    'internal/config': [
        'TestCredentialExpansion', 'TestPlainEmptyCredentialExpansion',
        'TestTransportHeadersReserved', 'TestHeaderSyntax', 'TestHeaderNameConflicts',
        'TestHeaderValueFromEnv',
    ],
    'internal/proxy': [
        'TestServe/unknown_host', 'TestServe/post_rejected', 'TestServe/delete_rejected',
        'TestSiteIsolation', 'TestS3HeaderBoundaries', 'TestS3RedirectIsPrivate',
        'TestAccessDeniedMeansNotFound', 'TestBrokenCredentialsAreBadGateway',
        'TestGeneratedResponseHeaders', 'TestCustomNotFoundMetadata',
        'TestAdmissionLimits', 'TestConcurrentAdmission', 'TestLookupBudgetAcrossFallbacks',
    ],
    'internal/s3': ['TestClientDoesNotFollowRedirects', 'TestStalledBodyTimesOut'],
    'internal/server': [
        'TestResponseHeadersOverHTTP', 'TestShutdownDuringTransfer/drain',
        'TestShutdownDuringTransfer/process_deadline',
        *(f'TestTruncatedResponseAbortsEveryProtocol/http{i}/{framing}'
          for i in (1, 2, 3) for framing in ('length', 'chunked')),
    ],
    'internal/tlsstore': ['TestSNIAndReload', 'TestWatchRotation'],
    'internal/deploytest': [
        'TestAdminBoundaryFixtures', 'TestHelmNetworkPolicy', 'TestKustomizeNetworkPolicy',
    ],
}


def check(events, required):
    missing = required.copy()
    failed = set()
    for event in events:
        name = event.get('Test')
        if not name:
            continue
        key = event['Package'], name
        if event['Action'] == 'pass':
            missing.discard(key)
        elif event['Action'] in ('skip', 'fail'):
            failed.add(key)
    return missing | failed


if __name__ == '__main__':
    mode = sys.argv[1]
    required = {(MODULE + pkg, name) for pkg, names in TESTS.items()
                if (pkg == 'internal/deploytest') == (mode == 'deploy') for name in names}
    if mode == 'filter':
        names = sorted({name.split('/')[0] for _, name in required})
        print('^(' + '|'.join(names) + ')$')
    elif mode in ('go', 'deploy') and required:
        problems = check(map(json.loads, sys.stdin), required)
        for pkg, name in sorted(problems):
            print(f'Missing, skipped or failed: {pkg} {name}', file=sys.stderr)
        if problems:
            sys.exit(1)
        print(f'{len(required)} required {mode} scenarios passed')
    else:
        sys.exit('Expected a non-empty go or deploy suite')
