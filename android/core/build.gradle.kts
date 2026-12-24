plugins { id("org.jetbrains.kotlin.jvm") }

java {
    sourceCompatibility = JavaVersion.VERSION_17
    targetCompatibility = JavaVersion.VERSION_17
}
kotlin { compilerOptions { jvmTarget.set(org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_17) } }

dependencies {
    // Android has org.json built in. Elsewhere, tests bring their own.
    compileOnly("org.json:json:20240303")
    testImplementation("org.json:json:20240303")
    testImplementation(kotlin("test"))
}

tasks.test { useJUnitPlatform() }

// Prints the classpath that scripts/interop-test.sh runs the receiver with.
tasks.register("testClasspath") {
    dependsOn("testClasses")
    val cp = sourceSets["test"].runtimeClasspath
    doLast { println("CP=" + cp.asPath) }
}
