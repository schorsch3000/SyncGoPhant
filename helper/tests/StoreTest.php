<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper\Tests;

use SyncGoPhant\Helper\Fs;

final class StoreTest extends TempDirTestCase
{
    private function tmp(string $content): string
    {
        $tmp = $this->dir . '/.tmp-' . bin2hex(random_bytes(3));
        file_put_contents($tmp, $content);

        return $tmp;
    }

    public function testCompareAndSwap(): void
    {
        $c = $this->context();
        $abs = $this->dir . '/a.txt';

        $r = $c->store->commit('a.txt', $abs, $this->tmp('v1'), '-', sha1('v1'));
        self::assertSame('ok', $r['status']);
        self::assertSame('v1', file_get_contents($abs));

        $r = $c->store->commit('a.txt', $abs, $this->tmp('v2'), '-', sha1('v2'));
        self::assertSame('conflict', $r['status'], 'expected absent, but it exists');
        self::assertSame(sha1('v1'), $r['current']);

        $r = $c->store->commit('a.txt', $abs, $this->tmp('v2'), sha1('v1'), sha1('v2'));
        self::assertSame('ok', $r['status']);
        self::assertSame('v2', file_get_contents($abs));

        $trash = glob($c->paths->data . '/trash/*/a.txt.php') ?: [];
        self::assertCount(1, $trash, 'the old version went to the trash');
        self::assertStringEndsWith('v1', (string) file_get_contents($trash[0]));

        $journal = $c->journal->entries();
        self::assertCount(2, $journal);
        self::assertSame(['put', '-', sha1('v1')], [$journal[0]['op'], $journal[0]['o'], $journal[0]['n']]);
    }

    public function testKeepsTheModeOfReplacedFiles(): void
    {
        $abs = $this->write('x.sh', 'old');
        chmod($abs, 0755);
        $c = $this->context();
        $c->store->commit('x.sh', $abs, $this->tmp('new'), sha1('old'), sha1('new'));
        clearstatcache();
        self::assertSame(0755, fileperms($abs) & 0777);
    }

    public function testSymlinks(): void
    {
        $c = $this->context();
        $target = $this->write('secret.txt', 'do not touch');

        $r = $c->store->putLink('l', 'secret.txt', '-', Fs::linkHash('secret.txt'));
        self::assertSame('ok', $r['status']);
        self::assertSame('secret.txt', readlink($this->dir . '/l'));
        self::assertSame(Fs::linkHash('secret.txt'), Fs::current($this->dir . '/l'));

        // Replacing the link with a file must not write through it.
        $r = $c->store->commit('l', $this->dir . '/l', $this->tmp('file now'), Fs::linkHash('secret.txt'), sha1('file now'));
        self::assertSame('ok', $r['status']);
        self::assertFalse(is_link($this->dir . '/l'));
        self::assertSame('do not touch', file_get_contents($target));

        $r = $c->store->putLink('bad', 'x', '-', Fs::linkHash('other'));
        self::assertSame('error', $r['status']);
        self::assertSame('integrity', $r['code']);
    }
}
