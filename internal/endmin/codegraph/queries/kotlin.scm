(class_declaration (type_identifier) @name) @definition.class
(function_declaration (simple_identifier) @name) @definition.function
(object_declaration (type_identifier) @name) @definition.type
(package_header) @definition.module
(call_expression (simple_identifier) @reference.call)
(navigation_expression (navigation_suffix (simple_identifier) @reference.call))
