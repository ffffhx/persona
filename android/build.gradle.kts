plugins {
    alias(libs.plugins.kotlin.serialization) apply false
}

tasks.wrapper {
    gradleVersion = libs.versions.gradle.get()
    distributionType = Wrapper.DistributionType.BIN
    networkTimeout = 60_000
    retries = 3
}

// Single-command Gradle entry point for the Android chat-area anti-jump / scroll-stability gate.
// Mirrors the Web anti-jump E2E gate (web/e2e/chat-send-unpinned-no-scroll.mjs).
val androidAntiJumpRequested = gradle.startParameter.taskNames.any {
    it == "testAndroidAntiJump" || it.endsWith(":testAndroidAntiJump")
}
if (androidAntiJumpRequested) {
    subprojects {
        if (path == ":core:chatlist") {
            tasks.withType<Test>().configureEach {
                filter {
                    includeTestsMatching("persona.core.chatlist.*")
                }
            }
        } else if (path == ":feature:chat") {
            tasks.withType<Test>().configureEach {
                filter {
                    includeTestsMatching("persona.feature.chat.ChatAntiJumpGateTest")
                    includeTestsMatching("persona.feature.chat.ChatBottomOverscrollTest")
                    includeTestsMatching("persona.feature.chat.FoldHeaderAnchorTest")
                    includeTestsMatching("persona.feature.chat.StreamingReaderFramesTest")
                    includeTestsMatching("persona.feature.chat.ChatScrollRecompositionTest")
                }
            }
        }
    }
}

tasks.register("testAndroidAntiJump") {
    group = "verification"
    description = "Run the deterministic Android chat-area anti-jump & scroll-stability gate."
    dependsOn(":core:chatlist:testDebugUnitTest", ":feature:chat:testDebugUnitTest")
}
