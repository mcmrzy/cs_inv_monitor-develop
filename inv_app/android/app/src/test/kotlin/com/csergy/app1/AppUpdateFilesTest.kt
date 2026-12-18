package com.csergy.app1

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertThrows
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.DataOutputStream

class AppUpdateFilesTest {
    @get:Rule val files = TemporaryFolder()

    @Test fun reconstructsLiteralAndCopyBlocks() {
        val base = files.newFile().apply { writeText("1234567") }
        val patch = files.newFile()
        DataOutputStream(patch.outputStream()).use {
            it.writeBytes("CSAD1\n")
            it.writeByte(0)
            it.writeInt(2)
            it.writeBytes("AB")
            it.writeByte(1)
            it.writeInt(4)
            it.writeInt(2)
            it.writeByte(255)
        }
        val target = files.newFile()
        AppUpdateFiles.applyDelta(base, patch, target, 6)
        assertArrayEquals("AB3456".toByteArray(), target.readBytes())
        assertThrows(IllegalStateException::class.java) {
            AppUpdateFiles.applyDelta(base, patch, target, 5)
        }
    }

    @Test fun rejectsOutOfBoundsCopy() {
        val base = files.newFile().apply { writeText("123") }
        val patch = files.newFile()
        DataOutputStream(patch.outputStream()).use {
            it.writeBytes("CSAD1\n")
            it.writeByte(1)
            it.writeInt(3)
            it.writeInt(1)
            it.writeByte(255)
        }
        assertThrows(IllegalStateException::class.java) {
            AppUpdateFiles.applyDelta(base, patch, files.newFile(), 3)
        }
    }
}
