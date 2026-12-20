<?php

declare(strict_types=1);

use Rector\Config\RectorConfig;
use Rector\TypeDeclaration\Rector\Property\TypedPropertyFromAssignsRector;
use Rector\ValueObject\PhpVersion;

// The built helper must run on PHP 7.4: no rule may introduce newer syntax.
return RectorConfig::configure()
    ->withPaths([__DIR__ . '/src', __DIR__ . '/tests', __DIR__ . '/build.php'])
    ->withSkip([
        __DIR__ . '/tests/stubs',
        // zlib contexts are resources on PHP 7.4 (objects only since 8.0).
        TypedPropertyFromAssignsRector::class => [__DIR__ . '/src/Input.php', __DIR__ . '/src/Sealer.php'],
    ])
    ->withPhpVersion(PhpVersion::PHP_74)
    ->withPhpSets(php74: true)
    ->withPreparedSets(
        deadCode: true,
        codeQuality: true,
        typeDeclarations: true,
        codingStyle: true,
    );
