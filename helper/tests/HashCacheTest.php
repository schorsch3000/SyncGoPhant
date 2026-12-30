<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper\Tests;

use SyncGoPhant\Helper\HashCache;

final class HashCacheTest extends TempDirTestCase
{
    /**
     * @return array<int|string, int>
     */
    private static function oldStat(string $abs): array
    {
        touch($abs, time() - 60);
        clearstatcache();
        $st = stat($abs);
        self::assertIsArray($st);
        // ctime can't be set back: pretend it is old too, so the entry is cached.
        $st['ctime'] = time() - 60;

        return $st;
    }

    public function testGitHashOnlyWhenAsked(): void
    {
        $paths = $this->context()->paths;
        $abs = $this->write('a.txt', "hello\n");
        $st = self::oldStat($abs);
        $gitId = 'ce013625030ba8dba906f756967f9e9ca394464a'; // git hash-object of "hello\n"

        $c = new HashCache($paths);
        self::assertSame([sha1("hello\n"), null], $c->hash('a.txt', $abs, $st));
        $c->save(static fn (string $rel): bool => true);

        $c = new HashCache($paths);
        self::assertSame([sha1("hello\n"), $gitId], $c->hash('a.txt', $abs, $st, true), 'computed on demand');
        $c->save(static fn (string $rel): bool => true);

        // Now cached: even a normal walk returns it without rehashing.
        file_put_contents($abs, "HELLO\n"); // same size; the cache key decides
        touch($abs, $st['mtime']);
        $c = new HashCache($paths);
        self::assertSame([sha1("hello\n"), $gitId], $c->hash('a.txt', $abs, $st));
    }
}
